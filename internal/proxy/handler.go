package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"apitrust/internal/clientip"
	"apitrust/internal/config"
	"apitrust/internal/state"
)

type accountPolicy struct {
	hash    [sha256.Size]byte
	account config.Account
}

// Handler owns the external HTTP contract and delegates IP and lock decisions
// to their canonical package owners.
type Handler struct {
	server   config.ServerConfig
	resolver *clientip.Resolver
	store    *state.Store
	logger   *slog.Logger
	accounts map[string]accountPolicy
	proxies  map[string]*reverseProxy
	capacity chan struct{}
	dummy    [sha256.Size]byte
}

// NewHandler constructs immutable routing and reverse-proxy state. A nil
// transport uses one clone of http.DefaultTransport shared by all proxies.
func NewHandler(cfg *config.Config, resolver *clientip.Resolver, store *state.Store, logger *slog.Logger, transport http.RoundTripper) (*Handler, error) {
	if cfg == nil || resolver == nil || store == nil {
		return nil, errors.New("proxy: config, resolver, and store are required")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	transport = configuredTransport(transport, cfg.Server().ResponseHeaderTimeout())
	h := &Handler{
		server:   cfg.Server(),
		resolver: resolver,
		store:    store,
		logger:   logger,
		accounts: make(map[string]accountPolicy),
		proxies:  make(map[string]*reverseProxy),
		capacity: make(chan struct{}, cfg.Server().MaxConcurrentRequests()),
		dummy:    sha256.Sum256([]byte("apitrust-invalid-account")),
	}
	for _, account := range cfg.Accounts() {
		secret := account.Secret()
		h.accounts[account.ID()] = accountPolicy{hash: sha256.Sum256(secret), account: account}
		clear(secret)
	}
	for _, configured := range cfg.Proxies() {
		h.proxies[configured.ID()] = newReverseProxy(configured, h.server.Parameters(), h.server.ProxyPrefix(), transport)
	}
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	recorder := &responseRecorder{ResponseWriter: w, status: http.StatusOK}
	requestID := newRequestID()
	var accountID, proxyID, clientIP, decision string
	defer func() {
		h.logger.Info("request",
			"request_id", requestID,
			"account", accountID,
			"proxy", proxyID,
			"ip", clientIP,
			"decision", decision,
			"status", recorder.status,
			"duration_ms", time.Since(started).Milliseconds())
	}()

	if r.URL.Path == "/healthz" {
		if r.Method != http.MethodGet {
			decision = "method_not_allowed"
			writeError(recorder, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", 0)
			return
		}
		decision = "healthy"
		recorder.Header().Set("Content-Type", "text/plain; charset=utf-8")
		recorder.WriteHeader(http.StatusOK)
		_, _ = recorder.Write([]byte("ok\n"))
		return
	}

	if proxyID, ok := matchAPIStatusPath(r.URL.Path, h.server.ProxyPrefix()); ok {
		decision, accountID, proxyID, clientIP = h.serveAPIStatus(recorder, r, proxyID)
		return
	}

	filtered, accountValue, secretValue, proxyValue, err := h.validateRequest(r)
	if err != nil {
		decision = "bad_request"
		writeError(recorder, http.StatusBadRequest, "bad_request", "invalid request", 0)
		return
	}
	if filtered == nil {
		decision = "not_found"
		writeError(recorder, http.StatusNotFound, "not_found", "route not found", 0)
		return
	}

	ip, err := h.resolver.Resolve(r)
	if err != nil {
		decision = "invalid_client_ip"
		writeError(recorder, http.StatusBadRequest, "invalid_client_ip", "invalid client forwarding data", 0)
		return
	}
	clientIP = ip.String()

	policy, knownAccount := h.accounts[accountValue]
	want := h.dummy
	if knownAccount {
		want = policy.hash
	}
	supplied := sha256.Sum256([]byte(secretValue))
	authenticated := subtle.ConstantTimeCompare(supplied[:], want[:]) == 1 && knownAccount
	if !authenticated {
		decision = "unauthorized"
		writeError(recorder, http.StatusUnauthorized, "unauthorized", "invalid credentials", 0)
		return
	}
	accountID = policy.account.ID()

	rp, knownProxy := h.proxies[proxyValue]
	if !knownProxy {
		decision = "proxy_not_found"
		writeError(recorder, http.StatusNotFound, "not_found", "proxy not found", 0)
		return
	}
	proxyID = proxyValue
	if !policy.account.Allows(proxyValue) {
		decision = "forbidden"
		writeError(recorder, http.StatusForbidden, "forbidden", "proxy not authorized", 0)
		return
	}
	select {
	case h.capacity <- struct{}{}:
		defer func() { <-h.capacity }()
	default:
		decision = "service_unavailable"
		writeError(recorder, http.StatusServiceUnavailable, "service_unavailable", "service unavailable", 0)
		return
	}
	if r.ContentLength > h.server.MaxBodyBytes() {
		decision = "body_too_large"
		writeError(recorder, http.StatusRequestEntityTooLarge, "body_too_large", "request body too large", 0)
		return
	}

	body, err := readBoundedBody(r, h.server.MaxBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			decision = "body_too_large"
			writeError(recorder, http.StatusRequestEntityTooLarge, "body_too_large", "request body too large", 0)
		} else {
			decision = "bad_request"
			writeError(recorder, http.StatusBadRequest, "bad_request", "invalid request body", 0)
		}
		return
	}

	lock, err := h.store.Authorize(accountID, proxyID, ip)
	if err != nil {
		decision = "state_failure"
		writeError(recorder, http.StatusInternalServerError, "internal_error", "internal server error", 0)
		return
	}
	if !lock.Allowed {
		decision = "ip_locked"
		recorder.Header().Set("Retry-After", strconv.FormatInt(lock.RetryAfterSeconds, 10))
		writeError(recorder, http.StatusForbidden, "ip_locked", "client IP is locked", lock.RetryAfterSeconds)
		return
	}

	forward := r.Clone(r.Context())
	forward.URL = cloneURL(r.URL)
	forward.URL.Path, forward.URL.RawPath = trimProxyPrefix(forward.URL, h.server.ProxyPrefix())
	forward.URL.RawQuery = filtered.Encode()
	forward.Header = r.Header.Clone()
	forward.Body = io.NopCloser(bytes.NewReader(body))
	forward.ContentLength = int64(len(body))
	forward.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	forward = forward.WithContext(context.WithValue(forward.Context(), dispatchKey{}, dispatch{
		ip: ip, proto: proto, account: accountID, secret: secretValue, proxy: proxyID,
		proxyPrefix: h.server.ProxyPrefix(),
	}))

	ctx, cancel := context.WithTimeout(forward.Context(), h.server.UpstreamTimeout())
	defer cancel()
	decision = "allowed"
	rp.proxy.ServeHTTP(recorder, forward.WithContext(ctx))
}

// matchAPIStatusPath recognizes `/{proxy_id}/apistatus` and returns the proxy ID.
// It rejects paths under the configured proxy_prefix so the proxied routes keep
// their existing behavior, and rejects dot segments and control characters the
// same way validateRequest does.
func matchAPIStatusPath(pathValue, proxyPrefix string) (string, bool) {
	if !strings.HasSuffix(pathValue, "/apistatus") {
		return "", false
	}
	trimmed := strings.TrimSuffix(pathValue, "/apistatus")
	if trimmed == "" {
		return "", false
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	if strings.HasPrefix(pathValue, proxyPrefix) {
		return "", false
	}
	if strings.Contains(pathValue, "\\") || containsControl(pathValue) {
		return "", false
	}
	segments := strings.Split(trimmed, "/")
	if len(segments) != 2 {
		return "", false
	}
	proxyID := segments[1]
	if proxyID == "" || proxyID == "." || proxyID == ".." {
		return "", false
	}
	return proxyID, true
}

type apiStatusResponse struct {
	Proxy     string `json:"proxy"`
	Available bool   `json:"available"`
}

// serveAPIStatus authenticates and authorizes the caller against the proxy ID
// in the path, then returns the static enabled flag for that proxy. It reuses
// the same account/secret credential, allowed_proxies authorization, and IP
// lock chain as proxied requests so the status endpoint cannot be used to
// enumerate proxies or bypass the lock.
func (h *Handler) serveAPIStatus(w http.ResponseWriter, r *http.Request, proxyValue string) (decision, accountID, proxyID, clientIP string) {
	proxyID = proxyValue
	params := h.server.Parameters()
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		decision = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request", 0)
		return
	}
	accountValue, err := exactlyOne(values, params.Account())
	if err != nil {
		decision = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request", 0)
		return
	}
	secretValue, err := exactlyOne(values, params.Secret())
	if err != nil {
		decision = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request", 0)
		return
	}
	if dup := values[params.Proxy()]; len(dup) != 0 {
		decision = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request", 0)
		return
	}

	ip, err := h.resolver.Resolve(r)
	if err != nil {
		decision = "invalid_client_ip"
		writeError(w, http.StatusBadRequest, "invalid_client_ip", "invalid client forwarding data", 0)
		return
	}
	clientIP = ip.String()

	policy, knownAccount := h.accounts[accountValue]
	want := h.dummy
	if knownAccount {
		want = policy.hash
	}
	supplied := sha256.Sum256([]byte(secretValue))
	authenticated := subtle.ConstantTimeCompare(supplied[:], want[:]) == 1 && knownAccount
	if !authenticated {
		decision = "unauthorized"
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid credentials", 0)
		return
	}
	accountID = policy.account.ID()

	configured, knownProxy := h.proxies[proxyValue]
	if !knownProxy {
		decision = "proxy_not_found"
		writeError(w, http.StatusNotFound, "not_found", "proxy not found", 0)
		return
	}
	if !policy.account.Allows(proxyValue) {
		decision = "forbidden"
		writeError(w, http.StatusForbidden, "forbidden", "proxy not authorized", 0)
		return
	}

	lock, err := h.store.Authorize(accountID, proxyID, ip)
	if err != nil {
		decision = "state_failure"
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", 0)
		return
	}
	if !lock.Allowed {
		decision = "ip_locked"
		w.Header().Set("Retry-After", strconv.FormatInt(lock.RetryAfterSeconds, 10))
		writeError(w, http.StatusForbidden, "ip_locked", "client IP is locked", lock.RetryAfterSeconds)
		return
	}

	decision = "status_allowed"
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(apiStatusResponse{Proxy: proxyValue, Available: configured.enabled})
	return
}

func (h *Handler) validateRequest(r *http.Request) (url.Values, string, string, string, error) {
	prefix := h.server.ProxyPrefix()
	escaped := r.URL.EscapedPath()
	if !strings.HasPrefix(r.URL.Path, prefix) || !strings.HasPrefix(escaped, prefix) {
		return nil, "", "", "", nil
	}
	if strings.Contains(r.URL.Path, "\\") || containsControl(r.URL.Path) {
		return url.Values{}, "", "", "", errors.New("malformed path")
	}
	for _, segment := range strings.Split(r.URL.Path, "/") {
		if segment == "." || segment == ".." {
			return url.Values{}, "", "", "", errors.New("dot path segment")
		}
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return url.Values{}, "", "", "", err
	}
	params := h.server.Parameters()
	account, err := exactlyOne(values, params.Account())
	if err != nil {
		return url.Values{}, "", "", "", err
	}
	secret, err := exactlyOne(values, params.Secret())
	if err != nil {
		return url.Values{}, "", "", "", err
	}
	proxyID, err := exactlyOne(values, params.Proxy())
	if err != nil {
		return url.Values{}, "", "", "", err
	}
	values.Del(params.Account())
	values.Del(params.Secret())
	values.Del(params.Proxy())
	return values, account, secret, proxyID, nil
}

func exactlyOne(values url.Values, name string) (string, error) {
	current := values[name]
	if len(current) != 1 || current[0] == "" {
		return "", errors.New("control parameter must have exactly one nonempty value")
	}
	return current[0], nil
}

var errBodyTooLarge = errors.New("body too large")

func readBoundedBody(request *http.Request, limit int64) ([]byte, error) {
	if request.Body == nil {
		return nil, nil
	}
	body := request.Body
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	// Preserve both bytes already consumed and any unread tail for the caller.
	request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), body))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errBodyTooLarge
	}
	return data, nil
}

type errorResponse struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	RetryAfterSeconds int64  `json:"retry_after_seconds,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, message string, retry int64) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResponse{Code: code, Message: message, RetryAfterSeconds: retry})
}

type responseRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *responseRecorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.wroteHeader {
		return
	}
	w.status, w.wroteHeader = status, true
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseRecorder) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *responseRecorder) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *responseRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func newRequestID() string {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err == nil {
		return hex.EncodeToString(random)
	}
	sequence := fallbackRequestID.Add(1)
	digest := sha256.Sum256([]byte(strconv.FormatInt(time.Now().UnixNano(), 10) + ":" + strconv.FormatUint(sequence, 10)))
	return hex.EncodeToString(digest[:16])
}

var fallbackRequestID atomic.Uint64

func cloneURL(source *url.URL) *url.URL {
	result := *source
	return &result
}

func trimProxyPrefix(source *url.URL, prefix string) (string, string) {
	pathRemainder := "/" + strings.TrimPrefix(source.Path, prefix)
	escapedRemainder := "/" + strings.TrimPrefix(source.EscapedPath(), prefix)
	if escapedRemainder == (&url.URL{Path: pathRemainder}).EscapedPath() {
		return pathRemainder, ""
	}
	return pathRemainder, escapedRemainder
}

func containsControl(value string) bool {
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}

type dispatchKey struct{}

type dispatch struct {
	ip          netip.Addr
	proto       string
	account     string
	secret      string
	proxy       string
	proxyPrefix string
}
