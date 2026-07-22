package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validYAML = `version: 1
server:
  listen: ":9090"
  proxy_prefix: "/api/"
  state_file: "state.json"
  lock_duration: "31m"
  max_body_bytes: 1234
  max_concurrent_requests: 7
  upstream_timeout: "61s"
  response_header_timeout: "16s"
  shutdown_timeout: "11s"
  parameters:
    account: "acct"
    secret: "token"
    proxy: "target"
  trusted_proxies: ["127.0.0.1/32", "2001:db8::/32"]
accounts:
  - id: "alice"
    secret: "account-secret"
    allowed_proxies: ["primary"]
proxies:
  - id: "primary"
    base_url: "https://api.example.com/v1"
    headers:
      Authorization: "Bearer ${TEST_UPSTREAM_KEY}"
`

func TestLoadValid(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	cfg, err := loadYAML(t, validYAML)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	server := cfg.Server()
	if cfg.Version() != 1 || server.LockDuration() != 31*time.Minute || server.MaxConcurrentRequests() != 7 {
		t.Fatalf("unexpected compiled config: version=%d lock=%v", cfg.Version(), server.LockDuration())
	}
	if len(server.TrustedPrefixes()) != 2 {
		t.Fatalf("trusted prefixes = %d, want 2", len(server.TrustedPrefixes()))
	}
	account, ok := cfg.Account("alice")
	if !ok || string(account.Secret()) != "account-secret" || !account.Allows("primary") {
		t.Fatal("account lookup was not compiled correctly")
	}
	proxy, ok := cfg.Proxy("primary")
	if !ok || proxy.URL().String() != "https://api.example.com/v1" {
		t.Fatal("proxy URL was not compiled correctly")
	}
	proxy.URL().Host = "mutated.example"
	if got := proxy.URL().Host; got != "api.example.com" {
		t.Fatalf("proxy URL was mutated through accessor: host = %q", got)
	}
	if got := proxy.FixedHeaders()["Authorization"]; got != "Bearer upstream-secret" {
		t.Fatalf("resolved header = %q", got)
	}
	if !proxy.Enabled() {
		t.Fatal("proxy Enabled() = false, want default true when field omitted")
	}
	if strings.Contains(fmt.Sprintf("%v", cfg), "account-secret") || strings.Contains(fmt.Sprintf("%v", cfg), "upstream-secret") {
		t.Fatal("ordinary config formatting disclosed a resolved secret")
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := loadYAML(t, `version: 1
accounts:
  - id: alice
    secret: secret
    allowed_proxies: [primary]
proxies:
  - id: primary
    base_url: http://example.com
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	server := cfg.Server()
	if server.Listen() != ":8080" || server.ProxyPrefix() != "/proxy/" || server.StateFile() != "data/state.json" {
		t.Fatalf("defaults not applied: %+v", server)
	}
	if server.MaxBodyBytes() != 10*1024*1024 || server.MaxConcurrentRequests() != 32 || server.LockDuration() != 30*time.Minute {
		t.Fatal("limit or duration defaults not applied")
	}
	parameters := server.Parameters()
	if parameters.Account() != "account" || parameters.Secret() != "secret" || parameters.Proxy() != "proxy" {
		t.Fatalf("parameter defaults = %+v", parameters)
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")

	tests := []struct {
		name    string
		replace string
		with    string
	}{
		{"unsupported version", "version: 1", "version: 2"},
		{"missing version", "version: 1", ""},
		{"empty account ID", `id: "alice"`, `id: ""`},
		{"duplicate account ID", "accounts:\n", "accounts:\n  - id: alice\n    secret: account-secret\n    allowed_proxies: [primary]\n"},
		{"empty proxy ID", `id: "primary"`, `id: ""`},
		{"duplicate proxy ID", "proxies:\n", "proxies:\n  - id: primary\n    base_url: https://duplicate.example\n"},
		{"empty account secret", `secret: "account-secret"`, `secret: ""`},
		{"retired secret env field", `secret: "account-secret"`, `secret_env: "TEST_ACCOUNT_SECRET"`},
		{"unknown allowed proxy", `allowed_proxies: ["primary"]`, `allowed_proxies: ["missing"]`},
		{"duplicate parameters", `secret: "token"`, `secret: "acct"`},
		{"invalid prefix no leading slash", `proxy_prefix: "/api/"`, `proxy_prefix: "api/"`},
		{"invalid prefix no trailing slash", `proxy_prefix: "/api/"`, `proxy_prefix: "/api"`},
		{"prefix dot segment", `proxy_prefix: "/api/"`, `proxy_prefix: "/api/../admin/"`},
		{"prefix repeated separator", `proxy_prefix: "/api/"`, `proxy_prefix: "/api//v1/"`},
		{"prefix backslash", `proxy_prefix: "/api/"`, `proxy_prefix: "/api\\v1/"`},
		{"prefix query", `proxy_prefix: "/api/"`, `proxy_prefix: "/api/?x"`},
		{"prefix fragment", `proxy_prefix: "/api/"`, `proxy_prefix: "/api/#x"`},
		{"prefix whitespace", `proxy_prefix: "/api/"`, `proxy_prefix: "/api /"`},
		{"prefix encoded representation", `proxy_prefix: "/api/"`, `proxy_prefix: "/%61pi/"`},
		{"empty listen", `listen: ":9090"`, `listen: " "`},
		{"empty state file", `state_file: "state.json"`, `state_file: " "`},
		{"zero body limit", `max_body_bytes: 1234`, `max_body_bytes: 0`},
		{"negative body limit", `max_body_bytes: 1234`, `max_body_bytes: -1`},
		{"body limit overflow guard", `max_body_bytes: 1234`, fmt.Sprintf(`max_body_bytes: %d`, int64(math.MaxInt64))},
		{"zero concurrent requests", `max_concurrent_requests: 7`, `max_concurrent_requests: 0`},
		{"negative concurrent requests", `max_concurrent_requests: 7`, `max_concurrent_requests: -1`},
		{"invalid lock duration", `lock_duration: "31m"`, `lock_duration: "later"`},
		{"zero lock duration", `lock_duration: "31m"`, `lock_duration: "0s"`},
		{"zero upstream timeout", `upstream_timeout: "61s"`, `upstream_timeout: "0s"`},
		{"zero response header timeout", `response_header_timeout: "16s"`, `response_header_timeout: "0s"`},
		{"zero shutdown timeout", `shutdown_timeout: "11s"`, `shutdown_timeout: "0s"`},
		{"invalid trusted CIDR", `"127.0.0.1/32"`, `"127.0.0.1/99"`},
		{"relative proxy URL", `https://api.example.com/v1`, `/relative`},
		{"proxy URL without hostname", `https://api.example.com/v1`, `http://:8080`},
		{"unsupported proxy scheme", `https://api.example.com/v1`, `ftp://api.example.com/v1`},
		{"proxy URL userinfo", `https://api.example.com/v1`, `https://user:pass@api.example.com/v1`},
		{"proxy URL fragment", `https://api.example.com/v1`, `https://api.example.com/v1#fragment`},
		{"empty header env", `${TEST_UPSTREAM_KEY}`, `${TEST_EMPTY_HEADER}`},
		{"empty header reference", `${TEST_UPSTREAM_KEY}`, `${}`},
		{"invalid header reference", `${TEST_UPSTREAM_KEY}`, `${BAD-NAME}`},
		{"empty header name", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `"": "value"`},
		{"invalid header token", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `"Bad Header": "value"`},
		{"host header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `Host: "evil.example"`},
		{"hop by hop header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `Connection: "close"`},
		{"managed forwarded header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `fOrWaRdEd: "for=192.0.2.1"`},
		{"managed xff header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `x-forwarded-for: "192.0.2.1"`},
		{"managed real ip header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `X-Real-IP: "192.0.2.1"`},
		{"managed forwarded host header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `X-Forwarded-Host: "evil.example"`},
		{"managed forwarded proto header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `X-Forwarded-Proto: "https"`},
		{"managed forwarded port family header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `x-FoRwArDeD-pOrT: "443"`},
		{"managed forwarded prefix family header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `X-Forwarded-Prefix: "/spoofed"`},
		{"managed forwarded server family header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `X-Forwarded-Server: "spoofed.example"`},
		{"invalid header value", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `Authorization: "bad\r\nvalue"`},
		{"unknown field", `listen: ":9090"`, "listen: \":9090\"\n  mystery: true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := strings.Replace(validYAML, tt.replace, tt.with, 1)
			if _, err := loadYAML(t, yaml); err == nil {
				t.Fatal("Load() error = nil, want rejection")
			}
		})
	}
}

func TestLoadProxyEnabledFlag(t *testing.T) {
	t.Run("explicit false", func(t *testing.T) {
		yaml := strings.Replace(validYAML, `  - id: "primary"`, `  - id: "primary"
    enabled: false`, 1)
		t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
		cfg, err := loadYAML(t, yaml)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		proxy, _ := cfg.Proxy("primary")
		if proxy.Enabled() {
			t.Fatal("Enabled() = true, want false")
		}
	})
	t.Run("explicit true", func(t *testing.T) {
		yaml := strings.Replace(validYAML, `  - id: "primary"`, `  - id: "primary"
    enabled: true`, 1)
		t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
		cfg, err := loadYAML(t, yaml)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		proxy, _ := cfg.Proxy("primary")
		if !proxy.Enabled() {
			t.Fatal("Enabled() = false, want true")
		}
	})
}

func TestLoadRejectsExplicitNulls(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")

	tests := []struct {
		name    string
		replace string
		with    string
	}{
		{"defaultable scalar", `listen: ":9090"`, `listen: null`},
		{"server map", "server:\n", "server: null\nignored_server:\n"},
		{"parameters map", "  parameters:\n", "  parameters: null\n  ignored_parameters:\n"},
		{"nested parameter scalar", `account: "acct"`, `account: null`},
		{"proxy headers map", "    headers:\n", "    headers: null\n    ignored_headers:\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := strings.Replace(validYAML, tt.replace, tt.with, 1)
			if _, err := loadYAML(t, yaml); err == nil || !strings.Contains(err.Error(), "must not be null") {
				t.Fatalf("Load() error = %v, want explicit null rejection", err)
			}
		})
	}
}

func TestLoadRejectsTrailingDocument(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	if _, err := loadYAML(t, validYAML+"---\nversion: 1\n"); err == nil {
		t.Fatal("Load() error = nil, want trailing document rejection")
	}
}

func TestEnvironmentInterpolationIsLimitedToHeaders(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	t.Setenv("OTHER_VALUE", "expanded")
	yaml := strings.Replace(validYAML, `state_file: "state.json"`, `state_file: "${OTHER_VALUE}"`, 1)
	cfg, err := loadYAML(t, yaml)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Server().StateFile() != "${OTHER_VALUE}" {
		t.Fatalf("state_file = %q, want literal environment expression", cfg.Server().StateFile())
	}
}

func TestLoadRuntimeConfigIsImmutable(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	cfg, err := loadYAML(t, validYAML)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	account, _ := cfg.Account("alice")
	account.secret[0] = 'X'
	account.allowed["other"] = struct{}{}
	account.allowedProxies[0] = "other"
	proxy, _ := cfg.Proxy("primary")
	proxy.headers["Authorization"] = "changed"
	proxy.baseURL.Host = "changed.example"
	accounts := cfg.Accounts()
	accounts[0].id = "changed"
	proxies := cfg.Proxies()
	proxies[0].id = "changed"
	prefixes := cfg.Server().TrustedPrefixes()
	prefixes[0] = prefixes[1]

	account, _ = cfg.Account("alice")
	proxy, _ = cfg.Proxy("primary")
	if string(account.Secret()) != "account-secret" || account.Allows("other") || account.AllowedProxies()[0] != "primary" {
		t.Fatal("account runtime config was externally mutated")
	}
	if proxy.FixedHeaders()["Authorization"] != "Bearer upstream-secret" || proxy.URL().Host != "api.example.com" {
		t.Fatal("proxy runtime config was externally mutated")
	}
	if _, ok := cfg.Account("changed"); ok {
		t.Fatal("account collection mutation changed lookup")
	}
}

func TestFormattingRedactsSecretsForAllGoFormats(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	cfg, err := loadYAML(t, validYAML)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	account, _ := cfg.Account("alice")
	proxy, _ := cfg.Proxy("primary")
	for _, value := range []any{cfg, *cfg, account, proxy} {
		for _, format := range []string{"%v", "%+v", "%#v"} {
			got := fmt.Sprintf(format, value)
			if strings.Contains(got, "account-secret") || strings.Contains(got, "upstream-secret") {
				t.Fatalf("format %s disclosed a secret: %s", format, got)
			}
		}
	}
}

func TestHeaderEnvironmentValueIsNotReparsed(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "literal ${NOT_A_REFERENCE}")
	cfg, err := loadYAML(t, validYAML)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	proxy, _ := cfg.Proxy("primary")
	if got := proxy.FixedHeaders()["Authorization"]; got != "Bearer literal ${NOT_A_REFERENCE}" {
		t.Fatalf("resolved header = %q", got)
	}
}

func TestAddedValidationErrorsAreSpecific(t *testing.T) {
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	t.Setenv("TEST_EMPTY_HEADER", "")
	tests := []struct{ name, old, replacement, want string }{
		{"prefix", `proxy_prefix: "/api/"`, `proxy_prefix: "/api//"`, "proxy_prefix"},
		{"header name", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `"Bad Header": value`, "invalid fixed header name"},
		{"header management", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `Host: value`, "managed or hop-by-hop"},
		{"header value", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, `Authorization: "bad\r\nvalue"`, "invalid value"},
		{"duplicate logical header", `Authorization: "Bearer ${TEST_UPSTREAM_KEY}"`, "Authorization: first\n      authorization: second", "duplicate fixed header name"},
		{"malformed reference", `${TEST_UPSTREAM_KEY}`, `${UNCLOSED`, "invalid or unclosed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAML(t, strings.Replace(validYAML, tt.old, tt.replacement, 1))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func loadYAML(t *testing.T, contents string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return Load(path)
}
