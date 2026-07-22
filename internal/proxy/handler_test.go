package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"apitrust/internal/clientip"
	"apitrust/internal/config"
	"apitrust/internal/state"
)

type capturedRequest struct {
	method, path, rawPath, query, host, body string
	header                                   http.Header
}

func TestProxyPreservesAndFiltersRequest(t *testing.T) {
	received := make(chan capturedRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- capturedRequest{r.Method, r.URL.Path, r.URL.RawPath, r.URL.RawQuery, r.Host, string(body), r.Header.Clone()}
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("response"))
	}))
	defer upstream.Close()

	h, _ := newTestHandler(t, upstream.URL+"/v1?base=a%2Fb&secret=base-secret&proxy=base-proxy", 1024, time.Second, map[string]string{"Authorization": "Bearer fixed", "X-Fixed": "configured"}, nil)
	req := httptest.NewRequest(http.MethodPost, "http://attacker.invalid/proxy/chat%2Fpart/safe?account=alice&secret=correct-secret&proxy=main&z=a%2Fb", strings.NewReader("payload"))
	req.RemoteAddr = "203.0.113.9:1234"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Authorization", "Bearer client")
	req.Header.Set("X-Fixed", "client")
	req.Header.Set("X-Custom", "preserved")
	req.Header.Set("Connection", "X-Hop-By-Hop")
	req.Header.Set("X-Hop-By-Hop", "remove-me")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("Proxy-Connection", "keep-alive")
	req.Header.Set("TE", "gzip")
	req.Header.Set("Trailer", "X-Trailer")
	req.Header.Set("Upgrade", "example")
	req.Header.Set("Forwarded", "for=192.0.2.1")
	req.Header.Set("X-Forwarded-For", "192.0.2.2")
	req.Header.Set("X-Real-IP", "192.0.2.3")
	req.Header.Set("X-Forwarded-Host", "spoofed.invalid")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Port", "443")
	req.Header.Set("X-Forwarded-Prefix", "/spoofed")
	req.Header.Set("X-Forwarded-Server", "spoofed.invalid")
	req.Header["x-FoRwArDeD-Custom"] = []string{"spoofed"}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated || w.Body.String() != "response" || w.Header().Get("X-Upstream") != "yes" {
		t.Fatalf("response = %d %q headers=%v", w.Code, w.Body.String(), w.Header())
	}
	got := <-received
	if got.method != http.MethodPost || got.body != "payload" || got.path != "/v1/chat/part/safe" || got.rawPath != "/v1/chat%2Fpart/safe" {
		t.Fatalf("request preservation: %+v", got)
	}
	if got.host != strings.TrimPrefix(upstream.URL, "http://") {
		t.Fatalf("host = %q", got.host)
	}
	query, err := jsonQuery(got.query)
	if err != nil || query.Get("base") != "a/b" || query.Get("z") != "a/b" || query.Has("account") || query.Has("secret") || query.Has("proxy") {
		t.Fatalf("query = %q parsed=%v err=%v", got.query, query, err)
	}
	if got.header.Get("Authorization") != "Bearer fixed" || got.header.Get("X-Fixed") != "configured" || got.header.Get("X-Custom") != "preserved" {
		t.Fatalf("headers = %v", got.header)
	}
	for _, name := range []string{"Connection", "X-Hop-By-Hop", "Keep-Alive", "Proxy-Connection", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		if got.header.Get(name) != "" {
			t.Errorf("hop-by-hop header %q reached upstream: %q", name, got.header.Get(name))
		}
	}
	if got.header.Get("X-Forwarded-For") != "203.0.113.9" || got.header.Get("X-Forwarded-Host") != "" || got.header.Get("X-Forwarded-Proto") != "https" || got.header.Get("Forwarded") != "" || got.header.Get("X-Real-IP") != "" || got.header.Get("X-Forwarded-Port") != "" || got.header.Get("X-Forwarded-Prefix") != "" || got.header.Get("X-Forwarded-Server") != "" || got.header.Get("X-Forwarded-Custom") != "" {
		t.Fatalf("forwarding headers = %v", got.header)
	}
}

func TestProxyRewritesSameUpstreamRedirects(t *testing.T) {
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/relative":
			w.Header().Set("Location", "/admin/aut_error.html?account=stale&x=1#reason")
		case "/absolute":
			w.Header().Set("Location", upstreamURL+"/next?secret=stale")
		case "/external":
			w.Header().Set("Location", "https://example.org/login")
		case "/malformed":
			w.Header().Set("Location", "://bad")
		}
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)
	tests := []struct {
		path string
		want string
	}{
		{"/proxy/relative", "/proxy/admin/aut_error.html?account=alice&proxy=main&secret=correct-secret&x=1#reason"},
		{"/proxy/absolute", "/proxy/next?account=alice&proxy=main&secret=correct-secret"},
		{"/proxy/external", "https://example.org/login"},
		{"/proxy/malformed", "://bad"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, validRequest(http.MethodGet, tt.path, nil))
			if w.Code != http.StatusFound || w.Header().Get("Location") != tt.want {
				t.Fatalf("response=%d Location=%q, want %q", w.Code, w.Header().Get("Location"), tt.want)
			}
		})
	}
}

func TestProxyRewritesCookieScope(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "session=abc; Path=/admin; Domain=upstream.internal; HttpOnly; SameSite=Lax")
		w.Header().Add("Set-Cookie", "root=one; Path=/; Secure")
		w.Header().Add("Set-Cookie", "unscoped=yes")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/cookies", nil))
	got := w.Header().Values("Set-Cookie")
	want := []string{
		"session=abc; Path=/proxy/admin; HttpOnly; SameSite=Lax",
		"root=one; Path=/proxy/; Secure",
		"unscoped=yes",
	}
	if w.Code != http.StatusNoContent || !slices.Equal(got, want) {
		t.Fatalf("response=%d Set-Cookie=%q, want %q", w.Code, got, want)
	}
}

func TestProxyLeavesUnsafeResponseHeadersUnchanged(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/v1%2Fadmin?keep=one;two")
		w.Header().Add("Set-Cookie", "outside=yes; Path=/admin; Domain=upstream.internal")
		w.Header().Add("Set-Cookie", "future=yes; Path=/v1/admin; Domain=upstream.internal; Priority=High")
		w.Header().Add("Set-Cookie", "bad-samesite=yes; Path=/v1/admin; Domain=upstream.internal; SameSite=invalid")
		w.Header().Add("Set-Cookie", "bad-secure=yes; Path=/v1/admin; Domain=upstream.internal; Secure=value")
		w.Header().Add("Set-Cookie", "bad-max-age=yes; Path=/v1/admin; Domain=upstream.internal; Max-Age=+10")
		w.Header().Add("Set-Cookie", "duplicate=yes; Path=/v1/admin; Domain=upstream.internal; SameSite=Lax; SameSite=Strict")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	h, _ := newTestHandler(t, upstream.URL+"/v1", 100, time.Second, nil, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/start", nil))
	if got := w.Header().Get("Location"); got != "/v1%2Fadmin?keep=one;two" {
		t.Fatalf("Location=%q", got)
	}
	wantCookies := []string{
		"outside=yes; Path=/admin; Domain=upstream.internal",
		"future=yes; Path=/v1/admin; Domain=upstream.internal; Priority=High",
		"bad-samesite=yes; Path=/v1/admin; Domain=upstream.internal; SameSite=invalid",
		"bad-secure=yes; Path=/v1/admin; Domain=upstream.internal; Secure=value",
		"bad-max-age=yes; Path=/v1/admin; Domain=upstream.internal; Max-Age=+10",
		"duplicate=yes; Path=/v1/admin; Domain=upstream.internal; SameSite=Lax; SameSite=Strict",
	}
	if got := w.Header().Values("Set-Cookie"); !slices.Equal(got, wantCookies) {
		t.Fatalf("Set-Cookie=%q, want %q", got, wantCookies)
	}
}

func TestProxyRewritesCookieWhenTransportResponseHasNoRequest(t *testing.T) {
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Header: http.Header{
				"Set-Cookie": {"session=abc; Path=/v1/admin; Domain=upstream.internal; HttpOnly"},
			},
			Body: io.NopCloser(strings.NewReader("")),
		}, nil
	})
	h, _ := newTestHandlerConfigured(t, "http://upstream.example/v1", 100, time.Second, nil, nil, 32, nil, transport)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/start", nil))
	if got := w.Header().Get("Set-Cookie"); got != "session=abc; Path=/proxy/admin; HttpOnly" {
		t.Fatalf("Set-Cookie=%q", got)
	}
}

func TestHandlerSharesSuppliedTransportAcrossProxies(t *testing.T) {
	supplied := &http.Transport{ResponseHeaderTimeout: 17 * time.Second}
	h, _ := newTestHandlerConfigured(t, "https://example.com", 1024, time.Second, nil, nil, 32, nil, supplied)

	for id, configured := range h.proxies {
		if configured.proxy.Transport != supplied {
			t.Fatalf("proxy %q does not use the supplied transport", id)
		}
	}
}

func TestRejectsDotSegmentsAfterOneDecode(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL+"/v1", 100, time.Second, nil, nil)
	for _, path := range []string{
		"/proxy/./x", "/proxy/../x", "/proxy/%2e/x", "/proxy/%2E/x",
		"/proxy/%2e%2e/x", "/proxy/%2E%2e/x", "/proxy/x/%2e./y",
	} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, validRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls=%d", calls.Load())
	}
}

func TestClientAuthorizationPreservedWithoutFixedOverride(t *testing.T) {
	received := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received <- r.Header.Get("Authorization") }))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)
	req := validRequest(http.MethodGet, "/proxy/", nil)
	req.Header.Set("Authorization", "Bearer client")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || <-received != "Bearer client" {
		t.Fatalf("status=%d authorization mismatch", w.Code)
	}
}

func TestDeniedRequestsNeverCallUpstream(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 4, time.Second, nil, nil)

	tests := []struct {
		name, target, remote string
		body                 io.Reader
		length               int64
		want                 int
	}{
		{"route", "/other?account=alice&secret=correct-secret&proxy=main", "203.0.113.1:1", nil, 0, 404},
		{"missing", "/proxy/?account=alice&secret=correct-secret", "203.0.113.1:1", nil, 0, 400},
		{"duplicate encoded", "/proxy/?account=alice&%61ccount=bob&secret=correct-secret&proxy=main", "203.0.113.1:1", nil, 0, 400},
		{"duplicate secret", "/proxy/?account=alice&secret=correct-secret&secret=other&proxy=main", "203.0.113.1:1", nil, 0, 400},
		{"duplicate proxy", "/proxy/?account=alice&secret=correct-secret&proxy=main&proxy=other", "203.0.113.1:1", nil, 0, 400},
		{"unknown account", "/proxy/?account=nobody&secret=correct-secret&proxy=missing", "203.0.113.1:1", nil, 0, 401},
		{"wrong secret", "/proxy/?account=alice&secret=wrong&proxy=missing", "203.0.113.1:1", nil, 0, 401},
		{"unknown proxy", "/proxy/?account=alice&secret=correct-secret&proxy=missing", "203.0.113.1:1", nil, 0, 404},
		{"forbidden proxy", "/proxy/?account=alice&secret=correct-secret&proxy=other", "203.0.113.1:1", nil, 0, 403},
		{"known oversized", "/proxy/?account=alice&secret=correct-secret&proxy=main", "203.0.113.1:1", strings.NewReader("12345"), 5, 413},
		{"chunked oversized", "/proxy/?account=alice&secret=correct-secret&proxy=main", "203.0.113.1:1", strings.NewReader("12345"), -1, 413},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, test.target, test.body)
			req.RemoteAddr, req.ContentLength = test.remote, test.length
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != test.want || (test.want != 404 || test.name != "route") && w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("response = %d %q %v", w.Code, w.Body.String(), w.Header())
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
}

func TestProcessingPrecedenceAndOversizeDoesNotBind(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 4, time.Second, nil, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})

	request := func(secret, forwarded, remote, body string, length int64) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/proxy/?account=alice&secret="+secret+"&proxy=main", strings.NewReader(body))
		req.RemoteAddr, req.ContentLength = remote, length
		if forwarded != "" {
			req.Header.Set("Forwarded", forwarded)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if got := request("wrong", "", "203.0.113.1:1", "12345", 5); got.Code != 401 {
		t.Fatalf("unauthenticated oversized=%d", got.Code)
	}
	if got := request("wrong", "for=unknown", "127.0.0.1:1", "12345", 5); got.Code != 400 {
		t.Fatalf("malformed forwarding precedence=%d", got.Code)
	}
	if got := request("correct-secret", "", "203.0.113.1:1", "12345", -1); got.Code != 413 {
		t.Fatalf("authenticated oversized=%d", got.Code)
	}
	if got := request("correct-secret", "", "203.0.113.2:1", "ok", 2); got.Code != 200 {
		t.Fatalf("oversized request bound state: %d %s", got.Code, got.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d", calls.Load())
	}
}

func TestConcurrentRequestBudgetFailsClosedAndReleases(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/hold" {
			entered <- struct{}{}
			<-release
		}
	}))
	defer upstream.Close()
	h, _ := newTestHandlerWithCapacity(t, upstream.URL, 100, time.Second, nil, nil, 1, nil)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/hold", nil))
		firstDone <- w
	}()
	<-entered

	excessBody := io.NopCloser(strings.NewReader("untouched"))
	excess := httptest.NewRequest(http.MethodPost, "/proxy/excess?account=bob&secret=bob-secret&proxy=other", excessBody)
	excess.RemoteAddr = "198.51.100.2:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, excess)
	remaining, err := io.ReadAll(excess.Body)
	if w.Code != http.StatusServiceUnavailable || string(remaining) != "untouched" || err != nil || calls.Load() != 1 {
		t.Fatalf("overload status=%d body=%q unread=%q err=%v calls=%d", w.Code, w.Body.String(), remaining, err, calls.Load())
	}
	if w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), `"service_unavailable"`) {
		t.Fatalf("overload response=%q headers=%v", w.Body.String(), w.Header())
	}

	releaseOnce.Do(func() { close(release) })
	if first := <-firstDone; first.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%q", first.Code, first.Body.String())
	}

	// A different IP can create bob/other's first binding, proving overload did
	// not mutate that key, and the upstream call proves capacity was released.
	after := httptest.NewRequest(http.MethodGet, "/proxy/after?account=bob&secret=bob-secret&proxy=other", nil)
	after.RemoteAddr = "198.51.100.3:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, after)
	if w.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("after release status=%d body=%q calls=%d", w.Code, w.Body.String(), calls.Load())
	}
}

func TestConcurrentRequestBudgetReleasesAfterTransportFailure(t *testing.T) {
	tests := []struct {
		name       string
		failure    error
		wantStatus int
	}{
		{"transport failure", errors.New("dial detail that must stay private"), http.StatusBadGateway},
		{"pre-header timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int64
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return nil, test.failure
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("recovered")),
				}, nil
			})
			h, _ := newTestHandlerConfigured(t, "http://upstream.example", 100, time.Second, nil, nil, 1, nil, transport)

			first := httptest.NewRecorder()
			h.ServeHTTP(first, validRequest(http.MethodGet, "/proxy/first", nil))
			if first.Code != test.wantStatus {
				t.Fatalf("failed dispatch status=%d body=%q", first.Code, first.Body.String())
			}
			second := httptest.NewRecorder()
			h.ServeHTTP(second, validRequest(http.MethodGet, "/proxy/second", nil))
			if second.Code != http.StatusOK || second.Body.String() != "recovered" || calls.Load() != 2 {
				t.Fatalf("following dispatch status=%d body=%q calls=%d", second.Code, second.Body.String(), calls.Load())
			}
		})
	}
}

func TestHandlerGeneratedErrorsAreSanitized(t *testing.T) {
	const fixedSecret = "fixed-header-top-secret"
	type errorCase struct {
		name       string
		wantStatus int
		request    func(*testing.T) (*Handler, *http.Request)
		forbidden  []string
	}
	standard := func(t *testing.T, target string) (*Handler, *http.Request) {
		h, _ := newTestHandler(t, "http://127.0.0.1:1", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil)
		req := httptest.NewRequest(http.MethodPost, target, nil)
		req.RemoteAddr = "203.0.113.9:1"
		return h, req
	}
	tests := []errorCase{
		{"400", 400, func(t *testing.T) (*Handler, *http.Request) {
			h, req := standard(t, "/proxy/?account=alice&account=other")
			return h, req
		}, nil},
		{"401 generic auth", 401, func(t *testing.T) (*Handler, *http.Request) {
			h, _ := newTestHandler(t, "http://127.0.0.1:1", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil)
			req := httptest.NewRequest(http.MethodGet, "/proxy/?account=private-account&secret=supplied-wrong-secret&proxy=main", nil)
			req.RemoteAddr = "203.0.113.9:1"
			return h, req
		}, []string{"private-account"}},
		{"403", 403, func(t *testing.T) (*Handler, *http.Request) {
			h, req := standard(t, "/proxy/?account=alice&secret=correct-secret&proxy=other")
			return h, req
		}, nil},
		{"404", 404, func(t *testing.T) (*Handler, *http.Request) {
			h, req := standard(t, "/proxy/?account=alice&secret=correct-secret&proxy=missing")
			return h, req
		}, nil},
		{"413", 413, func(t *testing.T) (*Handler, *http.Request) {
			h, _ := newTestHandler(t, "http://127.0.0.1:1", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil)
			return h, validRequest(http.MethodPost, "/proxy/", strings.NewReader("oversized"))
		}, nil},
		{"500", 500, func(t *testing.T) (*Handler, *http.Request) {
			h, store := newTestHandler(t, "http://127.0.0.1:1", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil)
			if err := os.Mkdir(store.path, 0o700); err != nil {
				t.Fatal(err)
			}
			return h, validRequest(http.MethodGet, "/proxy/", nil)
		}, []string{"state.json", "replace state", "temporary"}},
		{"502", 502, func(t *testing.T) (*Handler, *http.Request) {
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("raw transport detail") })
			h, _ := newTestHandlerConfigured(t, "http://upstream.example", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil, 1, nil, transport)
			return h, validRequest(http.MethodGet, "/proxy/", nil)
		}, []string{"raw transport detail", "upstream.example"}},
		{"503", 503, func(t *testing.T) (*Handler, *http.Request) {
			h, _ := newTestHandlerConfigured(t, "http://127.0.0.1:1", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil, 1, nil, nil)
			h.capacity <- struct{}{}
			t.Cleanup(func() { <-h.capacity })
			return h, validRequest(http.MethodGet, "/proxy/", nil)
		}, nil},
		{"504", 504, func(t *testing.T) (*Handler, *http.Request) {
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
			h, _ := newTestHandlerConfigured(t, "http://upstream.example", 4, time.Second, map[string]string{"X-Upstream-Key": fixedSecret}, nil, 1, nil, transport)
			return h, validRequest(http.MethodGet, "/proxy/", nil)
		}, []string{"context deadline exceeded", "upstream.example"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, req := test.request(t)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != test.wantStatus || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("response=%d body=%q headers=%v", w.Code, w.Body.String(), w.Header())
			}
			for _, value := range append([]string{"correct-secret", "supplied-wrong-secret", fixedSecret}, test.forbidden...) {
				if strings.Contains(w.Body.String(), value) {
					t.Errorf("error body disclosed %q: %s", value, w.Body.String())
				}
			}
		})
	}
}

func TestTrustedForwardingAndIPLock(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})

	first := validRequest(http.MethodGet, "/proxy/", nil)
	first.RemoteAddr = "127.0.0.1:1"
	first.Header.Set("X-Forwarded-For", "198.51.100.1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, first)
	if w.Code != 200 {
		t.Fatalf("first = %d %s", w.Code, w.Body.String())
	}

	locked := validRequest(http.MethodGet, "/proxy/", nil)
	locked.RemoteAddr = "127.0.0.1:1"
	locked.Header.Set("X-Forwarded-For", "198.51.100.2")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, locked)
	if w.Code != 403 || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), `"retry_after_seconds"`) || calls.Load() != 1 {
		t.Fatalf("locked = %d %q headers=%v calls=%d", w.Code, w.Body.String(), w.Header(), calls.Load())
	}

	malformed := validRequest(http.MethodGet, "/proxy/", nil)
	malformed.RemoteAddr = "127.0.0.1:1"
	malformed.Header.Set("Forwarded", "for=unknown")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, malformed)
	if w.Code != 400 || calls.Load() != 1 {
		t.Fatalf("malformed = %d calls=%d", w.Code, calls.Load())
	}
}

func TestStatePersistenceFailureIsSanitizedAndFailClosed(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h, store := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)
	if err := os.Mkdir(store.path, 0o700); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/", nil))
	if w.Code != 500 || calls.Load() != 0 || !strings.Contains(w.Body.String(), `"internal_error"`) {
		t.Fatalf("response=%d %q calls=%d", w.Code, w.Body.String(), calls.Load())
	}
	for _, forbidden := range []string{"state.json", "replace state", "temporary"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatalf("error exposed %q: %s", forbidden, w.Body.String())
		}
	}
}

func TestAPIStatusEndpoint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)

	statusRequest := func(path string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.9:1234"
		return req
	}

	t.Run("available when enabled default", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/main/apistatus?account=alice&secret=correct-secret"))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("status=%d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"proxy":"main"`) || !strings.Contains(w.Body.String(), `"available":true`) {
			t.Fatalf("body=%q", w.Body.String())
		}
	})

	t.Run("unauthorized wrong secret", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/main/apistatus?account=alice&secret=wrong"))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d", w.Code)
		}
	})

	t.Run("forbidden unauthorized proxy", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/other/apistatus?account=alice&secret=correct-secret"))
		if w.Code != http.StatusForbidden {
			t.Fatalf("status=%d", w.Code)
		}
	})

	t.Run("not found unknown proxy", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/missing/apistatus?account=alice&secret=correct-secret"))
		if w.Code != http.StatusNotFound {
			t.Fatalf("status=%d", w.Code)
		}
	})

	t.Run("bad request missing secret", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/main/apistatus?account=alice"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d", w.Code)
		}
	})

	t.Run("bad request explicit proxy param rejected", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, statusRequest("/main/apistatus?account=alice&secret=correct-secret&proxy=main"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d", w.Code)
		}
	})
}

func TestAPIStatusDisabledProxyReportsUnavailable(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	h, _ := newTestHandlerWithEnabled(t, upstream.URL, map[string]bool{"main": false, "other": true})

	req := httptest.NewRequest(http.MethodGet, "/main/apistatus?account=alice&secret=correct-secret", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"available":false`) {
		t.Fatalf("body=%q", w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/other/apistatus?account=bob&secret=bob-secret", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"available":true`) {
		t.Fatalf("body=%q", w.Body.String())
	}
}

func TestAPIStatusIPLockEnforced(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})

	first := httptest.NewRequest(http.MethodGet, "/main/apistatus?account=alice&secret=correct-secret", nil)
	first.RemoteAddr = "127.0.0.1:1"
	first.Header.Set("X-Forwarded-For", "198.51.100.1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, first)
	if w.Code != http.StatusOK {
		t.Fatalf("first=%d %s", w.Code, w.Body.String())
	}

	locked := httptest.NewRequest(http.MethodGet, "/main/apistatus?account=alice&secret=correct-secret", nil)
	locked.RemoteAddr = "127.0.0.1:1"
	locked.Header.Set("X-Forwarded-For", "198.51.100.2")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, locked)
	if w.Code != http.StatusForbidden || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), `"ip_locked"`) {
		t.Fatalf("locked=%d %q headers=%v", w.Code, w.Body.String(), w.Header())
	}
}

func TestAPIStatusDoesNotConflictWithProxyPrefix(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)

	// A path that starts with proxy_prefix must not be intercepted by the status matcher.
	req := httptest.NewRequest(http.MethodGet, "/proxy/main/apistatus?account=alice&secret=correct-secret&proxy=main", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	// This routes through the proxy path, upstream returns 200.
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
}

func TestHealthContract(t *testing.T) {
	h, _ := newTestHandler(t, "http://127.0.0.1:1", 100, time.Second, nil, nil)
	for _, test := range []struct {
		method string
		want   int
	}{{http.MethodGet, 200}, {http.MethodPost, 405}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(test.method, "/healthz", nil))
		if w.Code != test.want {
			t.Fatalf("%s health = %d", test.method, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz/", nil))
	if w.Code != 404 {
		t.Fatalf("non-exact health = %d", w.Code)
	}
}

func TestUpstreamFailureAndTimeout(t *testing.T) {
	t.Run("failure", func(t *testing.T) {
		h, _ := newTestHandler(t, "http://127.0.0.1:1", 100, time.Second, nil, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/", nil))
		if w.Code != 502 || !strings.Contains(w.Body.String(), `"bad_gateway"`) {
			t.Fatalf("response = %d %q", w.Code, w.Body.String())
		}
	})
	t.Run("timeout", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond)
			_, _ = w.Write([]byte("late"))
		}))
		defer upstream.Close()
		h, _ := newTestHandler(t, upstream.URL, 100, 30*time.Millisecond, nil, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, validRequest(http.MethodGet, "/proxy/", nil))
		if w.Code != 504 || !strings.Contains(w.Body.String(), `"gateway_timeout"`) {
			t.Fatalf("response = %d %q", w.Code, w.Body.String())
		}
	})
	t.Run("post-header timeout truncates committed stream", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "11")
			_, _ = w.Write([]byte("first"))
			w.(http.Flusher).Flush()
			time.Sleep(150 * time.Millisecond)
			_, _ = w.Write([]byte("second"))
		}))
		defer upstream.Close()
		h, _ := newTestHandler(t, upstream.URL, 100, 30*time.Millisecond, nil, nil)
		server := httptest.NewServer(h)
		defer server.Close()

		response, err := http.Get(server.URL + "/proxy/?account=alice&secret=correct-secret&proxy=main")
		if err != nil {
			t.Fatalf("get committed response: %v", err)
		}
		defer response.Body.Close()
		body, readErr := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusOK || string(body) != "first" || readErr == nil {
			t.Fatalf("status=%d body=%q readErr=%v", response.StatusCode, body, readErr)
		}
		if strings.Contains(string(body), "gateway_timeout") || strings.Contains(string(body), "bad_gateway") {
			t.Fatalf("committed stream contains rewritten error: %q", body)
		}
	})
}

func TestStreamingResponseAndLogRedaction(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("first"))
		flusher.Flush()
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("second"))
	}))
	defer upstream.Close()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, map[string]string{"X-Key": "fixed-top-secret"}, logger)
	req := validRequest(http.MethodPost, "/proxy/stream?ordinary=value", strings.NewReader("body-top-secret"))
	req.URL.RawQuery += "&note=query-top-secret"
	req.Header.Set("X-Request-ID", "correct-secret")
	req.Header.Set("X-Cross-Field", "fixed-top-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "firstsecond" {
		t.Fatalf("response = %d %q", w.Code, w.Body.String())
	}
	text := logs.String()
	for _, forbidden := range []string{"correct-secret", "fixed-top-secret", "body-top-secret", "query-top-secret", "ordinary=value", "/proxy/stream"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("logs contain %q: %s", forbidden, text)
		}
	}
	for _, expected := range []string{`"account":"alice"`, `"proxy":"main"`, `"decision":"allowed"`} {
		if !strings.Contains(text, expected) {
			t.Fatalf("logs missing %q: %s", expected, text)
		}
	}
}

func TestBoundedReadRestoresInboundBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 100, time.Second, nil, nil)
	req := validRequest(http.MethodPost, "/proxy/", strings.NewReader("reusable"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	remaining, err := io.ReadAll(req.Body)
	if err != nil || string(remaining) != "reusable" {
		t.Fatalf("inbound body=%q err=%v", remaining, err)
	}
}

func TestOversizedBoundedReadRestoresInboundBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("oversized request reached upstream")
	}))
	defer upstream.Close()
	h, _ := newTestHandler(t, upstream.URL, 4, time.Second, nil, nil)
	req := validRequest(http.MethodPost, "/proxy/", strings.NewReader("oversized"))
	req.ContentLength = -1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	remaining, err := io.ReadAll(req.Body)
	if w.Code != http.StatusRequestEntityTooLarge || err != nil || string(remaining) != "oversized" {
		t.Fatalf("status=%d inbound body=%q err=%v", w.Code, remaining, err)
	}
}

type informationalWriter struct {
	header   http.Header
	statuses []int
	body     bytes.Buffer
}

func (w *informationalWriter) Header() http.Header            { return w.header }
func (w *informationalWriter) WriteHeader(status int)         { w.statuses = append(w.statuses, status) }
func (w *informationalWriter) Write(data []byte) (int, error) { return w.body.Write(data) }

func TestResponseRecorderInformationalIsNotFinal(t *testing.T) {
	underlying := &informationalWriter{header: make(http.Header)}
	recorder := &responseRecorder{ResponseWriter: underlying, status: http.StatusOK}
	recorder.WriteHeader(http.StatusEarlyHints)
	recorder.WriteHeader(http.StatusCreated)
	if fmt.Sprint(underlying.statuses) != "[103 201]" || recorder.status != 201 || !recorder.wroteHeader {
		t.Fatalf("statuses=%v recorder=%+v", underlying.statuses, recorder)
	}
}

func TestResponseRecorderSwitchingProtocolsIsFinal(t *testing.T) {
	underlying := &informationalWriter{header: make(http.Header)}
	recorder := &responseRecorder{ResponseWriter: underlying, status: http.StatusOK}
	recorder.WriteHeader(http.StatusSwitchingProtocols)
	recorder.WriteHeader(http.StatusOK)
	if fmt.Sprint(underlying.statuses) != "[101]" || recorder.status != http.StatusSwitchingProtocols || !recorder.wroteHeader {
		t.Fatalf("statuses=%v recorder=%+v", underlying.statuses, recorder)
	}
}

func TestResponseRecorderUnwrap(t *testing.T) {
	underlying := httptest.NewRecorder()
	recorder := &responseRecorder{ResponseWriter: underlying}
	if recorder.Unwrap() != underlying {
		t.Fatal("Unwrap did not return underlying writer")
	}
}

func TestCachedReverseProxyConcurrentRequestsDoNotContaminate(t *testing.T) {
	const requests = 24
	type seenRequest struct{ path, query, body string }
	seen := make(chan seenRequest, requests)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- seenRequest{r.URL.EscapedPath(), r.URL.Query().Get("value"), string(body)}
	}))
	defer upstream.Close()
	h, _ := newTestHandlerWithCapacity(t, upstream.URL+"/base", 100, time.Second, nil, nil, requests, nil)

	start := make(chan struct{})
	done := make(chan int, requests)
	for i := 0; i < requests; i++ {
		go func(i int) {
			<-start
			value := fmt.Sprintf("item-%02d", i)
			req := validRequest(http.MethodPost, "/proxy/"+value+"%2Fpart?value="+value, strings.NewReader(value))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			done <- w.Code
		}(i)
	}
	close(start)
	for i := 0; i < requests; i++ {
		if status := <-done; status != http.StatusOK {
			t.Fatalf("concurrent status=%d", status)
		}
	}
	got := make(map[string]seenRequest, requests)
	for i := 0; i < requests; i++ {
		current := <-seen
		got[current.query] = current
	}
	for i := 0; i < requests; i++ {
		value := fmt.Sprintf("item-%02d", i)
		current := got[value]
		if current.path != "/base/"+value+"%2Fpart" || current.body != value {
			t.Fatalf("request %q contaminated: %+v", value, current)
		}
	}
}

type testStore struct {
	store *state.Store
	path  string
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newTestHandler(t *testing.T, baseURL string, maxBody int64, timeout time.Duration, headers map[string]string, logger *slog.Logger, trusted ...[]netip.Prefix) (*Handler, *testStore) {
	t.Helper()
	var prefixes []netip.Prefix
	if len(trusted) != 0 {
		prefixes = trusted[0]
	}
	return newTestHandlerWithCapacity(t, baseURL, maxBody, timeout, headers, logger, 32, prefixes)
}

func newTestHandlerWithCapacity(t *testing.T, baseURL string, maxBody int64, timeout time.Duration, headers map[string]string, logger *slog.Logger, maxConcurrent int, trusted []netip.Prefix) (*Handler, *testStore) {
	return newTestHandlerConfigured(t, baseURL, maxBody, timeout, headers, logger, maxConcurrent, trusted, nil)
}

func newTestHandlerWithEnabled(t *testing.T, baseURL string, enabledByProxy map[string]bool) (*Handler, *testStore) {
	t.Helper()
	var proxyYAML strings.Builder
	for id, enabled := range enabledByProxy {
		proxyYAML.WriteString(fmt.Sprintf("  - id: %s\n    base_url: %q\n    enabled: %t\n", id, baseURL, enabled))
	}
	configText := fmt.Sprintf(`version: 1
server:
  proxy_prefix: /proxy/
  state_file: state.json
  lock_duration: 1h
  max_body_bytes: 100
  max_concurrent_requests: 32
  upstream_timeout: 1s
  response_header_timeout: 1s
accounts:
  - id: alice
    secret: correct-secret
    allowed_proxies: [main]
  - id: bob
    secret: bob-secret
    allowed_proxies: [other]
proxies:
%s
`, proxyYAML.String())
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v\n%s", err, configText)
	}
	resolver, err := clientip.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	store, err := state.Open(statePath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(cfg, resolver, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h, &testStore{store: store, path: statePath}
}

func newTestHandlerConfigured(t *testing.T, baseURL string, maxBody int64, timeout time.Duration, headers map[string]string, logger *slog.Logger, maxConcurrent int, trusted []netip.Prefix, transport http.RoundTripper) (*Handler, *testStore) {
	t.Helper()
	if headers == nil {
		headers = map[string]string{}
	}
	headerYAML := "    headers: {}\n"
	if len(headers) != 0 {
		headerYAML = "    headers:\n"
	}
	for name, value := range headers {
		headerYAML += fmt.Sprintf("      %s: %q\n", name, value)
	}
	configText := fmt.Sprintf(`version: 1
server:
  proxy_prefix: /proxy/
  state_file: state.json
  lock_duration: 1h
  max_body_bytes: %d
  max_concurrent_requests: %d
  upstream_timeout: %s
  response_header_timeout: %s
accounts:
  - id: alice
    secret: correct-secret
    allowed_proxies: [main]
  - id: bob
    secret: bob-secret
    allowed_proxies: [other]
proxies:
  - id: main
    base_url: %q
%s  - id: other
    base_url: %q
`, maxBody, maxConcurrent, timeout, timeout, baseURL, headerYAML, baseURL)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v\n%s", err, configText)
	}
	resolver, err := clientip.New(trusted)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	store, err := state.Open(statePath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(cfg, resolver, store, logger, transport)
	if err != nil {
		t.Fatal(err)
	}
	return h, &testStore{store: store, path: statePath}
}

func validRequest(method, path string, body io.Reader) *http.Request {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	req := httptest.NewRequest(method, path+separator+"account=alice&secret=correct-secret&proxy=main", body)
	req.RemoteAddr = "203.0.113.9:1234"
	return req
}

func jsonQuery(raw string) (values queryValues, err error) {
	parsed, err := url.ParseQuery(raw)
	return queryValues(parsed), err
}

type queryValues map[string][]string

func (v queryValues) Get(key string) string {
	if len(v[key]) == 0 {
		return ""
	}
	return v[key][0]
}
func (v queryValues) Has(key string) bool { _, ok := v[key]; return ok }
