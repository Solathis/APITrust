package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"apitrust/internal/clientip"
	"apitrust/internal/config"
)

type observedTransport struct {
	closed atomic.Bool
}

func (*observedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected round trip")
}

func (t *observedTransport) CloseIdleConnections() { t.closed.Store(true) }

func TestDefaultConfigArgument(t *testing.T) {
	deps := productionDependencies()
	var loaded string
	deps.loadConfig = func(path string) (*config.Config, error) {
		loaded = path
		return nil, errors.New("stop")
	}
	if status := run(context.Background(), nil, &bytes.Buffer{}, deps); status == 0 {
		t.Fatal("run returned success")
	}
	if loaded != "config.yaml" {
		t.Fatalf("loaded config path = %q", loaded)
	}
}

func TestStartupFailuresOccurBeforeListen(t *testing.T) {
	t.Setenv("TEST_ACCOUNT_SECRET", "account-secret")
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")

	tests := []struct {
		name       string
		configPath func(*testing.T) string
	}{
		{
			name: "invalid config",
			configPath: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(path, []byte("version: 2\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			},
		},
		{
			name: "malformed state",
			configPath: func(t *testing.T) string {
				dir := t.TempDir()
				statePath := filepath.Join(dir, "state.json")
				if err := os.WriteFile(statePath, []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
				return writeConfig(t, dir, statePath, "127.0.0.1:0")
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var listenCalls atomic.Int32
			deps := productionDependencies()
			deps.listen = func(string, string) (net.Listener, error) {
				listenCalls.Add(1)
				return nil, errors.New("must not listen")
			}
			var logs bytes.Buffer
			if status := run(context.Background(), []string{"-config", test.configPath(t)}, &logs, deps); status == 0 {
				t.Fatal("run returned success")
			}
			if got := listenCalls.Load(); got != 0 {
				t.Fatalf("listen called %d times", got)
			}
			if strings.Contains(logs.String(), "account-secret") || strings.Contains(logs.String(), "upstream-secret") {
				t.Fatalf("startup log contains a secret: %s", logs.String())
			}
		})
	}
}

func TestResolverFailureOccursBeforeListen(t *testing.T) {
	t.Setenv("TEST_ACCOUNT_SECRET", "account-secret")
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	dir := t.TempDir()
	configPath := writeConfig(t, dir, filepath.Join(dir, "state.json"), "127.0.0.1:0")

	deps := productionDependencies()
	deps.newResolver = func([]netip.Prefix) (*clientip.Resolver, error) {
		return nil, errors.New("resolver construction failed")
	}
	deps.listen = func(string, string) (net.Listener, error) {
		t.Fatal("listen called after resolver failure")
		return nil, nil
	}
	if status := run(context.Background(), []string{"-config", configPath}, &bytes.Buffer{}, deps); status == 0 {
		t.Fatal("run returned success")
	}
}

func TestListenerFailureIsSanitized(t *testing.T) {
	t.Setenv("TEST_ACCOUNT_SECRET", "account-secret")
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	dir := t.TempDir()
	configPath := writeConfig(t, dir, filepath.Join(dir, "state.json"), "127.0.0.1:0")

	deps := productionDependencies()
	deps.listen = func(string, string) (net.Listener, error) {
		return nil, errors.New("secret-bearing listener error")
	}
	var logs bytes.Buffer
	if status := run(context.Background(), []string{"-config", configPath}, &logs, deps); status == 0 {
		t.Fatal("run returned success")
	}
	if strings.Contains(logs.String(), configPath) || strings.Contains(logs.String(), "secret-bearing") {
		t.Fatalf("listener failure log was not sanitized: %s", logs.String())
	}
}

func TestServerHealthAndCancellation(t *testing.T) {
	t.Setenv("TEST_ACCOUNT_SECRET", "account-secret")
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	dir := t.TempDir()
	configPath := writeConfig(t, dir, filepath.Join(dir, "state.json"), "127.0.0.1:0")

	listenerReady := make(chan net.Listener, 1)
	deps := productionDependencies()
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err == nil {
			listenerReady <- listener
		}
		return listener, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan int, 1)
	go func() { result <- run(ctx, []string{"-config", configPath}, &bytes.Buffer{}, deps) }()

	listener := <-listenerReady
	response, err := http.Get("http://" + listener.Addr().String() + "/healthz")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("health status = %d", response.StatusCode)
	}
	cancel()
	select {
	case status := <-result:
		if status != 0 {
			t.Fatalf("run status = %d", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop after cancellation")
	}
}

func TestUnexpectedServeFailureReturnsNonzero(t *testing.T) {
	t.Setenv("TEST_ACCOUNT_SECRET", "account-secret")
	t.Setenv("TEST_UPSTREAM_KEY", "upstream-secret")
	dir := t.TempDir()
	configPath := writeConfig(t, dir, filepath.Join(dir, "state.json"), "127.0.0.1:0")

	deps := productionDependencies()
	transport := &observedTransport{}
	deps.newTransport = func(timeout time.Duration) transportOwner {
		if timeout != 15*time.Second {
			t.Errorf("response header timeout = %s", timeout)
		}
		return transport
	}
	deps.serve = func(server *http.Server, _ net.Listener) error {
		if server.ReadHeaderTimeout != readHeaderTimeout || server.ReadTimeout != 60*time.Second || server.WriteTimeout != 0 || server.IdleTimeout != idleTimeout || server.MaxHeaderBytes != maxHeaderBytes {
			t.Errorf("server timeouts = read-header %s read %s write %s idle %s max-header %d", server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout, server.IdleTimeout, server.MaxHeaderBytes)
		}
		return errors.New("serve failed")
	}
	if status := run(context.Background(), []string{"-config", configPath}, &bytes.Buffer{}, deps); status == 0 {
		t.Fatal("run returned success")
	}
	if !transport.closed.Load() {
		t.Fatal("transport idle connections were not closed")
	}
}

func writeConfig(t *testing.T, dir, statePath, listen string) string {
	t.Helper()
	configPath := filepath.Join(dir, "config.yaml")
	document := fmt.Sprintf(`version: 1
server:
  listen: %q
  state_file: %q
  shutdown_timeout: 1s
accounts:
  - id: alice
    secret_env: TEST_ACCOUNT_SECRET
    allowed_proxies: [upstream]
proxies:
  - id: upstream
    base_url: https://example.com
    headers:
      Authorization: "Bearer ${TEST_UPSTREAM_KEY}"
`, listen, filepath.ToSlash(statePath))
	if err := os.WriteFile(configPath, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return configPath
}
