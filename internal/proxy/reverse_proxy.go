package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"apitrust/internal/config"
)

type reverseProxy struct{ proxy *httputil.ReverseProxy }

func newReverseProxy(configured config.Proxy, parameters config.ParameterConfig, supplied http.RoundTripper, responseHeaderTimeout time.Duration) *reverseProxy {
	target := configured.URL()
	targetQuery := target.Query()
	targetQuery.Del(parameters.Account())
	targetQuery.Del(parameters.Secret())
	targetQuery.Del(parameters.Proxy())
	target.RawQuery = targetQuery.Encode()
	fixed := configured.FixedHeaders()
	transport := configuredTransport(supplied, responseHeaderTimeout)
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(request *httputil.ProxyRequest) {
			out := request.Out
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.Host = target.Host
			out.URL.Path, out.URL.RawPath = joinTargetPath(target, request.In.URL)
			out.URL.RawQuery = joinQuery(target.RawQuery, request.In.URL.RawQuery)

			for name, value := range fixed {
				out.Header.Set(name, value)
			}
			out.Header.Del("Forwarded")
			out.Header.Del("X-Forwarded-For")
			out.Header.Del("X-Real-IP")
			out.Header.Del("X-Forwarded-Host")
			out.Header.Del("X-Forwarded-Proto")
			if metadata, ok := request.In.Context().Value(dispatchKey{}).(dispatch); ok {
				out.Header.Set("X-Forwarded-For", metadata.ip.String())
				out.Header.Set("X-Forwarded-Proto", metadata.proto)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			status := http.StatusBadGateway
			code, message := "bad_gateway", "upstream request failed"
			var networkError net.Error
			if errors.Is(r.Context().Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout() {
				status, code, message = http.StatusGatewayTimeout, "gateway_timeout", "upstream request timed out"
			}
			writeError(w, status, code, message, 0)
		},
	}
	return &reverseProxy{proxy: rp}
}

func configuredTransport(supplied http.RoundTripper, timeout time.Duration) http.RoundTripper {
	if supplied == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = timeout
		return transport
	}
	if transport, ok := supplied.(*http.Transport); ok {
		clone := transport.Clone()
		clone.ResponseHeaderTimeout = timeout
		return clone
	}
	return supplied
}

func joinTargetPath(base, incoming *url.URL) (string, string) {
	baseEscaped := base.EscapedPath()
	incomingEscaped := incoming.EscapedPath()
	basePath := base.Path
	incomingPath := incoming.Path
	if baseEscaped == "" {
		baseEscaped, basePath = "/", "/"
	}
	joinedPath := joinPathText(basePath, incomingPath)
	joinedEscaped := joinPathText(baseEscaped, incomingEscaped)
	if joinedEscaped == (&url.URL{Path: joinedPath}).EscapedPath() {
		return joinedPath, ""
	}
	return joinedPath, joinedEscaped
}

func joinPathText(base, remainder string) string {
	switch {
	case strings.HasSuffix(base, "/") && strings.HasPrefix(remainder, "/"):
		return base + remainder[1:]
	case !strings.HasSuffix(base, "/") && !strings.HasPrefix(remainder, "/"):
		return base + "/" + remainder
	default:
		return base + remainder
	}
}

func joinQuery(base, incoming string) string {
	if base == "" {
		return incoming
	}
	if incoming == "" {
		return base
	}
	return base + "&" + incoming
}
