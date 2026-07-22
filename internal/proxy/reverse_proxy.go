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

type reverseProxy struct {
	proxy   *httputil.ReverseProxy
	enabled bool
}

func newReverseProxy(configured config.Proxy, parameters config.ParameterConfig, proxyPrefix string, transport http.RoundTripper) *reverseProxy {
	target := configured.URL()
	targetQuery := target.Query()
	targetQuery.Del(parameters.Account())
	targetQuery.Del(parameters.Secret())
	targetQuery.Del(parameters.Proxy())
	target.RawQuery = targetQuery.Encode()
	fixed := configured.FixedHeaders()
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

			for name := range out.Header {
				if strings.EqualFold(name, "Forwarded") || strings.EqualFold(name, "X-Real-IP") || strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
					delete(out.Header, name)
				}
			}
			for name, value := range fixed {
				out.Header.Set(name, value)
			}
			if metadata, ok := request.In.Context().Value(dispatchKey{}).(dispatch); ok {
				out.Header.Set("X-Forwarded-For", metadata.ip.String())
				out.Header.Set("X-Forwarded-Proto", metadata.proto)
			}
		},
		ModifyResponse: func(response *http.Response) error {
			rewriteSetCookies(response.Header, target.Path, proxyPrefix)
			if response.Request == nil {
				return nil
			}
			metadata, ok := response.Request.Context().Value(dispatchKey{}).(dispatch)
			if !ok {
				return nil
			}
			if location := response.Header.Get("Location"); location != "" {
				if rewritten, ok := rewriteLocation(location, target, response.Request.URL, parameters, metadata); ok {
					response.Header.Set("Location", rewritten)
				}
			}
			return nil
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
	return &reverseProxy{proxy: rp, enabled: configured.Enabled()}
}

func rewriteLocation(raw string, target, requestURL *url.URL, parameters config.ParameterConfig, metadata dispatch) (string, bool) {
	location, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	resolved := requestURL.ResolveReference(location)
	if !strings.EqualFold(resolved.Scheme, target.Scheme) || !strings.EqualFold(resolved.Host, target.Host) {
		return "", false
	}

	query, err := url.ParseQuery(resolved.RawQuery)
	if err != nil {
		return "", false
	}
	query.Set(parameters.Account(), metadata.account)
	query.Set(parameters.Secret(), metadata.secret)
	query.Set(parameters.Proxy(), metadata.proxy)
	resolved.RawQuery = query.Encode()
	resolved.Scheme = ""
	resolved.Host = ""
	resolved.User = nil
	pathValue, rawPath, ok := proxyResponsePath(target, resolved, metadata)
	if !ok {
		return "", false
	}
	resolved.Path, resolved.RawPath = pathValue, rawPath
	return resolved.String(), true
}

func proxyResponsePath(target, resolved *url.URL, metadata dispatch) (string, string, bool) {
	pathValue, rawPath := resolved.Path, resolved.RawPath
	basePath := strings.TrimSuffix(target.Path, "/")
	baseEscaped := strings.TrimSuffix(target.EscapedPath(), "/")
	resolvedEscaped := resolved.EscapedPath()
	if basePath != "" && basePath != "/" && (pathValue == basePath || strings.HasPrefix(pathValue, strings.TrimSuffix(basePath, "/")+"/")) {
		if resolvedEscaped != baseEscaped && !strings.HasPrefix(resolvedEscaped, baseEscaped+"/") {
			return "", "", false
		}
		pathValue = strings.TrimPrefix(pathValue, basePath)
		if rawPath != "" {
			rawPath = strings.TrimPrefix(rawPath, baseEscaped)
		}
	} else if basePath != "" && basePath != "/" {
		return "", "", false
	}
	prefix := metadata.proxyPrefix
	return joinPathText(prefix, pathValue), joinEscapedProxyPath(prefix, pathValue, rawPath), true
}

func joinEscapedProxyPath(prefix, plainPath, rawPath string) string {
	if rawPath == "" {
		return ""
	}
	joined := joinPathText((&url.URL{Path: prefix}).EscapedPath(), rawPath)
	if joined == (&url.URL{Path: joinPathText(prefix, plainPath)}).EscapedPath() {
		return ""
	}
	return joined
}

func rewriteSetCookies(header http.Header, targetPath, proxyPrefix string) {
	values := header.Values("Set-Cookie")
	if len(values) == 0 {
		return
	}
	rewritten := make([]string, len(values))
	for i, value := range values {
		cookie, err := http.ParseSetCookie(value)
		attributes, ok := parseCookieAttributes(value)
		if err != nil || len(cookie.Unparsed) != 0 || !ok {
			rewritten[i] = value
			continue
		}
		pathValue := cookie.Path
		if strings.HasPrefix(cookie.Path, "/") {
			base := strings.TrimSuffix(targetPath, "/")
			if base != "" && base != "/" && (pathValue == base || strings.HasPrefix(pathValue, base+"/")) {
				pathValue = strings.TrimPrefix(pathValue, base)
			} else if base != "" && base != "/" {
				rewritten[i] = value
				continue
			}
			pathValue = joinPathText(proxyPrefix, pathValue)
		}
		rewritten[i] = rewriteCookieAttributes(attributes, pathValue)
	}
	header.Del("Set-Cookie")
	for _, value := range rewritten {
		header.Add("Set-Cookie", value)
	}
}

func parseCookieAttributes(raw string) ([]string, bool) {
	parts := strings.Split(raw, ";")
	seen := make(map[string]struct{}, len(parts)-1)
	for _, part := range parts[1:] {
		attribute := strings.TrimSpace(part)
		name, value, hasValue := strings.Cut(attribute, "=")
		lowerName := strings.ToLower(name)
		if _, duplicate := seen[lowerName]; duplicate {
			return nil, false
		}
		seen[lowerName] = struct{}{}
		switch lowerName {
		case "domain", "path":
			if !hasValue || value == "" {
				return nil, false
			}
		case "expires":
			if !hasValue {
				return nil, false
			}
			if _, err := http.ParseTime(value); err != nil {
				return nil, false
			}
		case "max-age":
			if !hasValue || !validMaxAge(value) {
				return nil, false
			}
		case "samesite":
			if !hasValue || !strings.EqualFold(value, "Strict") && !strings.EqualFold(value, "Lax") && !strings.EqualFold(value, "None") {
				return nil, false
			}
		case "secure", "httponly", "partitioned":
			if hasValue {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return parts, true
}

func validMaxAge(value string) bool {
	if value == "" {
		return false
	}
	if value[0] == '-' {
		value = value[1:]
	}
	if value == "" {
		return false
	}
	for i := range value {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func rewriteCookieAttributes(parts []string, pathValue string) string {
	rewritten := []string{parts[0]}
	for _, part := range parts[1:] {
		attribute := strings.TrimSpace(part)
		name, _, _ := strings.Cut(attribute, "=")
		switch strings.ToLower(name) {
		case "domain":
			continue
		case "path":
			rewritten = append(rewritten, "Path="+pathValue)
		default:
			rewritten = append(rewritten, attribute)
		}
	}
	return strings.Join(rewritten, "; ")
}

func configuredTransport(supplied http.RoundTripper, timeout time.Duration) http.RoundTripper {
	if supplied == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = timeout
		return transport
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
