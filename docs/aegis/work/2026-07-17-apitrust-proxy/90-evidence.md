# Execution Evidence

Evidence is appended after each reviewed task. This record is advisory and does not grant completion authority.

## Task 1 - Static Configuration

- Files: `go.mod`, `go.sum`, `.gitignore`, `config.example.yaml`, `internal/config/config.go`, `internal/config/config_test.go`.
- Focused tests: passed.
- Race detector: passed.
- Vet: passed.
- Module tidy diff: clean.
- Specification review: passed.
- Code-quality review: passed.
- Drift: aligned with approved Sections 3, 4, and 14; no compatibility fallback or duplicate owner.

## Task 2 - Persistent IP Lock

- Files: `internal/state/store.go`, `internal/state/store_test.go`.
- Focused tests, race detector, and vet: passed.
- Strict state-format and restart verification: passed.
- Injected precommit and postcommit filesystem failure verification: passed.
- Concurrent first-bind and expired-rebind verification: passed.
- Specification review: passed.
- Code-quality review: passed.
- Drift: aligned with approved Sections 5 and 8; rename is the visible commit point, and no alternate state owner or compatibility parser exists.

## Task 3 - Trusted Client IP

- Files: `internal/clientip/resolver.go`, `internal/clientip/resolver_test.go`.
- Focused tests, race detector, and vet: passed.
- Untrusted spoof, trusted-hop traversal, all-trusted chain, IPv4/IPv6/mapped address, and malformed header tests: passed.
- Strict RFC 7239 and RFC 3986 recognized-parameter validation: passed.
- Specification review: passed.
- Code-quality review: passed.
- Drift: aligned with approved Section 6; no permissive fallback or alternate trust resolver exists.
- Residual nonblocking evidence gap: no fuzz target; resource bounding relies on the production HTTP server header limit.

## Task 4 - Authenticated Reverse Proxy

- Files: `internal/proxy/handler.go`, `internal/proxy/reverse_proxy.go`, `internal/proxy/handler_test.go`; bounded config additions in `internal/config` and `config.example.yaml`.
- Full tests, race detector, and vet: passed.
- Denial paths make no upstream call; oversized and overload paths do not bind state: passed.
- Path/query/control filtering, fixed-header precedence, regenerated forwarding identity, body limits, streaming, timeout, and logging tests: passed.
- Specification review: passed against the clarified streaming timeout contract.
- Code-quality review: passed.
- Drift: aligned; no request-controlled upstream authority, Host promotion, managed-header override, or duplicate state/auth owner.
- Residual nonblocking cleanup: remove unused `dispatch.host`; concurrent cached-proxy test could use a stronger upstream overlap barrier.

## Task 5 - Executable Lifecycle

- Files: `cmd/apitrust/main.go`, `cmd/apitrust/main_test.go`; shared transport correction in `internal/proxy`.
- Full tests, race detector, vet, and Windows build: passed.
- Fail-before-listen, health/cancel shutdown, unexpected Serve failure, server timeout fields, transport sharing, and cleanup tests: passed.
- Specification review: passed.
- Code-quality review: passed.
- Drift: aligned; one executable lifecycle owner, one shared upstream transport, no hot reload/TLS/daemon compatibility surface.
- Residual nonblocking evidence gap: shutdown deadline forced-close branch lacks a deterministic blocked-handler test; `-h` currently exits successfully without displaying help.
