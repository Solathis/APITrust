package config

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	defaultListen                      = ":8080"
	defaultProxyPrefix                 = "/proxy/"
	defaultStateFile                   = "data/state.json"
	defaultLockDuration                = "30m"
	defaultMaxBodyBytes          int64 = 10 * 1024 * 1024
	defaultUpstreamTimeout             = "60s"
	defaultResponseHeaderTimeout       = "15s"
	defaultShutdownTimeout             = "10s"
	defaultMaxConcurrentRequests       = 32
)

var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

var forbiddenHeaders = map[string]struct{}{
	"connection": {}, "host": {}, "keep-alive": {}, "proxy-authenticate": {},
	"proxy-authorization": {}, "proxy-connection": {}, "te": {}, "trailer": {},
	"transfer-encoding": {}, "upgrade": {},
	"forwarded": {}, "x-real-ip": {},
}

// Config is the immutable, compiled runtime configuration returned by Load.
type Config struct {
	version     int
	server      ServerConfig
	accounts    []Account
	proxies     []Proxy
	accountByID map[string]int
	proxyByID   map[string]int
}

type ServerConfig struct {
	listen                string
	proxyPrefix           string
	stateFile             string
	lockDuration          time.Duration
	maxBodyBytes          int64
	maxConcurrentRequests int
	upstreamTimeout       time.Duration
	responseHeaderTimeout time.Duration
	shutdownTimeout       time.Duration
	parameters            ParameterConfig
	trustedPrefixes       []netip.Prefix
}

type ParameterConfig struct{ account, secret, proxy string }

type Account struct {
	id             string
	secretEnv      string
	secret         []byte
	allowedProxies []string
	allowed        map[string]struct{}
}

type Proxy struct {
	id      string
	baseURL url.URL
	headers map[string]string
}

type diskConfig struct {
	Version  int           `yaml:"version"`
	Server   diskServer    `yaml:"server"`
	Accounts []diskAccount `yaml:"accounts"`
	Proxies  []diskProxy   `yaml:"proxies"`
}

type diskServer struct {
	Listen                string         `yaml:"listen"`
	ProxyPrefix           string         `yaml:"proxy_prefix"`
	StateFile             string         `yaml:"state_file"`
	LockDuration          string         `yaml:"lock_duration"`
	MaxBodyBytes          int64          `yaml:"max_body_bytes"`
	MaxConcurrentRequests int            `yaml:"max_concurrent_requests"`
	UpstreamTimeout       string         `yaml:"upstream_timeout"`
	ResponseHeaderTimeout string         `yaml:"response_header_timeout"`
	ShutdownTimeout       string         `yaml:"shutdown_timeout"`
	Parameters            diskParameters `yaml:"parameters"`
	TrustedProxies        []string       `yaml:"trusted_proxies"`
}

type diskParameters struct {
	Account string `yaml:"account"`
	Secret  string `yaml:"secret"`
	Proxy   string `yaml:"proxy"`
}

type diskAccount struct {
	ID             string   `yaml:"id"`
	SecretEnv      string   `yaml:"secret_env"`
	AllowedProxies []string `yaml:"allowed_proxies"`
}

type diskProxy struct {
	ID      string            `yaml:"id"`
	BaseURL string            `yaml:"base_url"`
	Headers map[string]string `yaml:"headers"`
}

func Load(filePath string) (*Config, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("inspect config: %w", err)
	}
	if err := rejectExplicitNulls(&document); err != nil {
		return nil, err
	}

	disk := defaultDiskConfig()
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&disk); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("decode trailing config: %w", err)
		}
		return nil, errors.New("config contains multiple YAML documents")
	}
	return compile(disk)
}

func rejectExplicitNulls(node *yaml.Node) error {
	if node.Tag == "!!null" {
		return fmt.Errorf("config field at line %d must not be null", node.Line)
	}
	for _, child := range node.Content {
		if err := rejectExplicitNulls(child); err != nil {
			return err
		}
	}
	return nil
}

func defaultDiskConfig() diskConfig {
	return diskConfig{Server: diskServer{
		Listen: defaultListen, ProxyPrefix: defaultProxyPrefix, StateFile: defaultStateFile,
		LockDuration: defaultLockDuration, MaxBodyBytes: defaultMaxBodyBytes,
		MaxConcurrentRequests: defaultMaxConcurrentRequests,
		UpstreamTimeout:       defaultUpstreamTimeout, ResponseHeaderTimeout: defaultResponseHeaderTimeout,
		ShutdownTimeout: defaultShutdownTimeout,
		Parameters:      diskParameters{Account: "account", Secret: "secret", Proxy: "proxy"},
	}}
}

func compile(d diskConfig) (*Config, error) {
	if d.Version != 1 {
		return nil, errors.New("version must be exactly 1")
	}
	server, err := compileServer(d.Server)
	if err != nil {
		return nil, err
	}
	c := &Config{version: d.Version, server: server, accountByID: make(map[string]int), proxyByID: make(map[string]int)}
	for _, raw := range d.Proxies {
		if strings.TrimSpace(raw.ID) == "" {
			return nil, errors.New("proxy ID must not be empty")
		}
		if _, exists := c.proxyByID[raw.ID]; exists {
			return nil, fmt.Errorf("duplicate proxy ID %q", raw.ID)
		}
		proxy, err := compileProxy(raw)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: %w", raw.ID, err)
		}
		c.proxyByID[raw.ID] = len(c.proxies)
		c.proxies = append(c.proxies, proxy)
	}
	for _, raw := range d.Accounts {
		if strings.TrimSpace(raw.ID) == "" {
			return nil, errors.New("account ID must not be empty")
		}
		if _, exists := c.accountByID[raw.ID]; exists {
			return nil, fmt.Errorf("duplicate account ID %q", raw.ID)
		}
		if strings.TrimSpace(raw.SecretEnv) == "" {
			return nil, fmt.Errorf("account %q: secret_env must not be empty", raw.ID)
		}
		secret := os.Getenv(raw.SecretEnv)
		if secret == "" {
			return nil, fmt.Errorf("account %q: environment variable %q is empty or unset", raw.ID, raw.SecretEnv)
		}
		a := Account{id: raw.ID, secretEnv: raw.SecretEnv, secret: []byte(secret), allowed: make(map[string]struct{}), allowedProxies: append([]string(nil), raw.AllowedProxies...)}
		for _, proxyID := range raw.AllowedProxies {
			if _, ok := c.proxyByID[proxyID]; !ok {
				return nil, fmt.Errorf("account %q: unknown allowed proxy %q", raw.ID, proxyID)
			}
			a.allowed[proxyID] = struct{}{}
		}
		c.accountByID[raw.ID] = len(c.accounts)
		c.accounts = append(c.accounts, a)
	}
	return c, nil
}

func compileServer(raw diskServer) (ServerConfig, error) {
	if strings.TrimSpace(raw.Listen) == "" || strings.TrimSpace(raw.StateFile) == "" {
		return ServerConfig{}, errors.New("server listen and state_file must not be empty")
	}
	if err := validateProxyPrefix(raw.ProxyPrefix); err != nil {
		return ServerConfig{}, err
	}
	if raw.MaxBodyBytes <= 0 || raw.MaxBodyBytes > math.MaxInt64-1 {
		return ServerConfig{}, errors.New("server max_body_bytes must be positive and at most MaxInt64-1")
	}
	if raw.MaxConcurrentRequests <= 0 {
		return ServerConfig{}, errors.New("server max_concurrent_requests must be positive")
	}
	params := []string{raw.Parameters.Account, raw.Parameters.Secret, raw.Parameters.Proxy}
	seen := make(map[string]struct{}, len(params))
	for _, name := range params {
		if strings.TrimSpace(name) == "" {
			return ServerConfig{}, errors.New("server parameter names must not be empty")
		}
		if _, exists := seen[name]; exists {
			return ServerConfig{}, errors.New("server parameter names must be distinct")
		}
		seen[name] = struct{}{}
	}
	s := ServerConfig{listen: raw.Listen, proxyPrefix: raw.ProxyPrefix, stateFile: raw.StateFile, maxBodyBytes: raw.MaxBodyBytes,
		maxConcurrentRequests: raw.MaxConcurrentRequests,
		parameters:            ParameterConfig{account: params[0], secret: params[1], proxy: params[2]}}
	var err error
	if s.lockDuration, err = positiveDuration("lock_duration", raw.LockDuration); err != nil {
		return ServerConfig{}, err
	}
	if s.upstreamTimeout, err = positiveDuration("upstream_timeout", raw.UpstreamTimeout); err != nil {
		return ServerConfig{}, err
	}
	if s.responseHeaderTimeout, err = positiveDuration("response_header_timeout", raw.ResponseHeaderTimeout); err != nil {
		return ServerConfig{}, err
	}
	if s.shutdownTimeout, err = positiveDuration("shutdown_timeout", raw.ShutdownTimeout); err != nil {
		return ServerConfig{}, err
	}
	for _, value := range raw.TrustedProxies {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return ServerConfig{}, fmt.Errorf("invalid trusted proxy CIDR %q: %w", value, err)
		}
		s.trustedPrefixes = append(s.trustedPrefixes, prefix.Masked())
	}
	return s, nil
}

func validateProxyPrefix(value string) error {
	if value == "" || value[0] != '/' || value[len(value)-1] != '/' || strings.ContainsAny(value, `\?#%`) {
		return errors.New("server proxy_prefix must be an absolute canonical path ending /")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("server proxy_prefix must be an absolute canonical path ending /")
		}
	}
	clean := path.Clean(value)
	if clean != "/" && clean+"/" != value {
		return errors.New("server proxy_prefix must be an absolute canonical path ending /")
	}
	return nil
}

func positiveDuration(name, raw string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("server %s must be a positive duration", name)
	}
	return d, nil
}

func compileProxy(raw diskProxy) (Proxy, error) {
	u, err := url.Parse(raw.BaseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Proxy{}, errors.New("base_url must be an absolute http or https URL")
	}
	if u.User != nil || u.Fragment != "" {
		return Proxy{}, errors.New("base_url must not contain user information or a fragment")
	}
	p := Proxy{id: raw.ID, baseURL: *u, headers: make(map[string]string, len(raw.Headers))}
	for name, template := range raw.Headers {
		if !validHeaderName(name) {
			return Proxy{}, fmt.Errorf("invalid fixed header name %q", name)
		}
		canonicalName := http.CanonicalHeaderKey(name)
		if _, exists := p.headers[canonicalName]; exists {
			return Proxy{}, fmt.Errorf("duplicate fixed header name %q", canonicalName)
		}
		lowerName := strings.ToLower(canonicalName)
		_, forbidden := forbiddenHeaders[lowerName]
		if forbidden || strings.HasPrefix(lowerName, "x-forwarded-") {
			return Proxy{}, fmt.Errorf("fixed header %q is managed or hop-by-hop", name)
		}
		value, err := resolveHeader(template)
		if err != nil {
			return Proxy{}, fmt.Errorf("header %q: %w", name, err)
		}
		if !validHeaderValue(value) {
			return Proxy{}, fmt.Errorf("fixed header %q has an invalid value", name)
		}
		p.headers[canonicalName] = value
	}
	return p, nil
}

func validHeaderName(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))) {
			return false
		}
	}
	return true
}

func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] == 127 || (value[i] < 32 && value[i] != '\t') {
			return false
		}
	}
	return true
}

func resolveHeader(template string) (string, error) {
	var result strings.Builder
	for offset := 0; offset < len(template); {
		start := strings.Index(template[offset:], "${")
		if start < 0 {
			result.WriteString(template[offset:])
			break
		}
		start += offset
		result.WriteString(template[offset:start])
		match := envReference.FindStringSubmatchIndex(template[start:])
		if match == nil || match[0] != 0 {
			return "", errors.New("invalid or unclosed environment reference")
		}
		name := template[start+match[2] : start+match[3]]
		value := os.Getenv(name)
		if value == "" {
			return "", fmt.Errorf("environment variable %q is empty or unset", name)
		}
		result.WriteString(value)
		offset = start + match[1]
	}
	return result.String(), nil
}

func (c Config) Format(s fmt.State, verb rune) {
	fmt.Fprint(s, "Config{version:", c.version, " server:", c.server, " accounts:", len(c.accounts), " proxies:", len(c.proxies), "}")
}
func (c Config) GoString() string { return fmt.Sprint(c) }
func (a Account) Format(s fmt.State, verb rune) {
	fmt.Fprintf(s, "Account{id:%q secret:[redacted] allowedProxies:%v}", a.id, a.allowedProxies)
}
func (a Account) GoString() string { return fmt.Sprint(a) }
func (p Proxy) Format(s fmt.State, verb rune) {
	fmt.Fprintf(s, "Proxy{id:%q baseURL:%q headers:[redacted]}", p.id, p.baseURL.String())
}
func (p Proxy) GoString() string { return fmt.Sprint(p) }

func (c *Config) Version() int         { return c.version }
func (c *Config) Server() ServerConfig { return c.server.copy() }
func (c *Config) Account(id string) (Account, bool) {
	i, ok := c.accountByID[id]
	if !ok {
		return Account{}, false
	}
	return c.accounts[i].copy(), true
}
func (c *Config) Proxy(id string) (Proxy, bool) {
	i, ok := c.proxyByID[id]
	if !ok {
		return Proxy{}, false
	}
	return c.proxies[i].copy(), true
}
func (c *Config) Accounts() []Account {
	result := make([]Account, len(c.accounts))
	for i := range c.accounts {
		result[i] = c.accounts[i].copy()
	}
	return result
}
func (c *Config) Proxies() []Proxy {
	result := make([]Proxy, len(c.proxies))
	for i := range c.proxies {
		result[i] = c.proxies[i].copy()
	}
	return result
}
func (s ServerConfig) copy() ServerConfig {
	s.trustedPrefixes = append([]netip.Prefix(nil), s.trustedPrefixes...)
	return s
}
func (a Account) copy() Account {
	allowed := a.allowed
	a.secret = append([]byte(nil), a.secret...)
	a.allowedProxies = append([]string(nil), a.allowedProxies...)
	a.allowed = make(map[string]struct{}, len(allowed))
	for id := range allowed {
		a.allowed[id] = struct{}{}
	}
	return a
}
func (p Proxy) copy() Proxy { p.headers = copyHeaders(p.headers); return p }
func copyHeaders(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for k, v := range source {
		result[k] = v
	}
	return result
}

func (s ServerConfig) Listen() string                       { return s.listen }
func (s ServerConfig) ProxyPrefix() string                  { return s.proxyPrefix }
func (s ServerConfig) StateFile() string                    { return s.stateFile }
func (s ServerConfig) LockDuration() time.Duration          { return s.lockDuration }
func (s ServerConfig) MaxBodyBytes() int64                  { return s.maxBodyBytes }
func (s ServerConfig) MaxConcurrentRequests() int           { return s.maxConcurrentRequests }
func (s ServerConfig) UpstreamTimeout() time.Duration       { return s.upstreamTimeout }
func (s ServerConfig) ResponseHeaderTimeout() time.Duration { return s.responseHeaderTimeout }
func (s ServerConfig) ShutdownTimeout() time.Duration       { return s.shutdownTimeout }
func (s ServerConfig) Parameters() ParameterConfig          { return s.parameters }
func (s ServerConfig) TrustedPrefixes() []netip.Prefix {
	return append([]netip.Prefix(nil), s.trustedPrefixes...)
}
func (p ParameterConfig) Account() string       { return p.account }
func (p ParameterConfig) Secret() string        { return p.secret }
func (p ParameterConfig) Proxy() string         { return p.proxy }
func (a Account) ID() string                    { return a.id }
func (a Account) SecretEnv() string             { return a.secretEnv }
func (a Account) Secret() []byte                { return append([]byte(nil), a.secret...) }
func (a Account) Allows(proxyID string) bool    { _, ok := a.allowed[proxyID]; return ok }
func (a Account) AllowedProxies() []string      { return append([]string(nil), a.allowedProxies...) }
func (p Proxy) ID() string                      { return p.id }
func (p Proxy) URL() *url.URL                   { result := p.baseURL; return &result }
func (p Proxy) FixedHeaders() map[string]string { return copyHeaders(p.headers) }
