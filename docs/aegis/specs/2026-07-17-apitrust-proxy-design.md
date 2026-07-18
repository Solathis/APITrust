# APITrust Proxy Design

Date: `2026-07-17`
Status: `approved for implementation`
ArchitectureReviewRequired: `yes`

## 1. Goal

Build a single-instance Go HTTP reverse proxy. A caller supplies an account, secret, and proxy ID. The service authenticates and authorizes the caller, enforces a persistent 30-minute IP lock for each account and proxy pair, and forwards an approved request to the configured upstream API.

Success means:

1. Credentials and proxy authorization are enforced before any upstream request.
2. Concurrent requests cannot bypass or race the IP lock.
3. A restart cannot clear active locks.
4. Authentication parameters and secrets are never forwarded or logged.
5. Proxy targets are selected only from validated static configuration.

## 2. Scope

### 2.1 Included

- Go HTTP service and executable.
- YAML static configuration.
- JSON persistent runtime state.
- Account and secret authentication.
- Per-account proxy authorization.
- Per-account, per-proxy IP locking.
- Trusted reverse-proxy client IP resolution.
- Full HTTP reverse proxying for common methods, paths, query parameters, headers, and bodies.
- Health endpoint, structured logging, timeouts, body-size limits, and graceful shutdown.
- Unit and integration tests for security-sensitive behavior.

### 2.2 Non-goals

- Multiple service instances sharing one state store.
- Redis, SQL, distributed locks, or high availability.
- Web administration UI or management API.
- Runtime account editing or configuration hot reload.
- Usage billing, quotas, or rate limiting beyond the IP lock.
- TLS certificate management inside the process; TLS may terminate at a trusted reverse proxy.

## 3. External Request Contract

The proxy endpoint accepts a configurable route prefix, defaulting to `/proxy/`. Three service-level query parameter names are configurable and default to:

- `account`: account identifier.
- `secret`: account credential.
- `proxy`: selected proxy configuration ID.

Example:

```text
POST /proxy/v1/chat?account=alice&secret=example&proxy=openai&stream=true
```

Before forwarding, the service removes all occurrences of the configured account, secret, and proxy query parameters. Other query parameters remain intact. Missing or repeated authentication parameters are rejected with `400 Bad Request`; the service must not ambiguously choose one duplicate value.

The route prefix is removed from the incoming path. The remainder is joined with the configured upstream base URL path without discarding either path prefix. Escaped paths must remain semantically equivalent and must not permit path confusion.

## 4. Static Configuration

YAML is the sole source of truth for static behavior. The configuration model contains:

```yaml
version: 1

server:
  listen: ":8080"
  proxy_prefix: "/proxy/"
  state_file: "data/state.json"
  lock_duration: "30m"
  max_body_bytes: 10485760
  max_concurrent_requests: 32
  upstream_timeout: "60s"
  response_header_timeout: "15s"
  shutdown_timeout: "10s"
  parameters:
    account: "account"
    secret: "secret"
    proxy: "proxy"
  trusted_proxies:
    - "127.0.0.1/32"

accounts:
  - id: "alice"
    secret: "replace-with-account-secret"
    allowed_proxies: ["openai"]

proxies:
  - id: "openai"
    base_url: "https://api.example.com/v1"
    headers:
      Authorization: "Bearer ${UPSTREAM_API_KEY}"
```

Account secrets are loaded as plaintext through `secret`. A fixed proxy header may contain `${ENV_NAME}` references, which are resolved from the environment during startup. Environment interpolation is not performed in any other YAML field. Empty account secrets and missing or empty referenced header values are invalid.

Responses preserve status and body. Relative redirects and absolute redirects to the configured upstream origin are rewritten through the configured proxy prefix with the authenticated request's control parameters only when query and escaped-path semantics can be preserved. Redirects to another origin, and same-origin redirects outside a configured non-root base path, remain unchanged. Response cookies have upstream domains removed and representable absolute paths mapped beneath the proxy prefix. Cookies outside a configured non-root base path, cookies with unknown or invalid attributes, and cookies that cannot be parsed remain unchanged as a whole. Response bodies are not rewritten.

Startup fails before listening when configuration contains:

- Duplicate or empty account or proxy IDs.
- A missing or unsupported configuration format version.
- Duplicate, empty, or conflicting parameter names.
- Empty account secrets.
- Unknown proxy IDs in an account authorization list.
- Invalid trusted-proxy CIDRs.
- Invalid durations, limits, route prefixes, or upstream URLs.
- Upstream URL schemes other than `http` or `https`.
- Upstream URLs containing user information or fragments.

## 5. Dynamic State

JSON is the sole source of truth for persisted runtime bindings. It stores no credentials or upstream secrets.

Each state key is the unambiguous pair `(account ID, proxy ID)` and contains:

- Bound client IP in canonical textual form.
- Lock expiration timestamp in UTC using RFC 3339 with sufficient precision.

State updates are serialized in-process. A changed state is written to a temporary file in the same directory, flushed, and atomically replaces the prior file. If persistence fails, the new binding or re-binding fails closed and the upstream is not called.

At startup:

- A missing state file means an empty state.
- Malformed or unsupported state fails startup rather than silently clearing locks.
- State entries for deleted accounts or proxies may be ignored during lookup but are not an alternate configuration source.

The first implementation targets exactly one process using the state file. Running multiple instances against the same file is unsupported.

## 6. IP Resolution

The direct TCP peer IP is authoritative unless that peer belongs to a configured trusted-proxy CIDR.

For a trusted peer, resolve the client from standardized forwarding information using a right-to-left trusted-hop algorithm. `Forwarded` or `X-Forwarded-For` parsing must reject malformed IP values. The selected client is the first untrusted hop when walking from the service toward the original client. `X-Real-IP` may be used only as a documented fallback when no forwarding chain is present.

Forwarding headers from untrusted peers are ignored. IPv4 and IPv6 addresses are normalized before comparison; ports and IPv4-mapped IPv6 notation cannot create distinct identities for the same address.

## 7. Authentication and Authorization

The processing order is:

1. Validate request shape and extract the three control parameters.
2. Resolve client IP.
3. Find the account and compare the supplied secret in constant time.
4. Find the proxy ID and verify it is in the account's allow-list.
5. Apply the IP-lock transition atomically.
6. Construct and send the upstream request.

Unknown accounts and wrong secrets return the same generic `401` response to reduce account enumeration. A valid account without access to a known proxy returns `403`. An unknown proxy returns `404` only after successful authentication; unauthenticated callers must not use the endpoint to enumerate proxy IDs.

## 8. IP Lock State Machine

The lock duration defaults to 30 minutes and is configurable globally.

For a given `(account, proxy)` pair:

1. No binding exists: persist the current IP with `locked_until = now + duration`, then allow.
2. The current IP equals the bound IP: allow without changing `locked_until`.
3. The IP differs and `now < locked_until`: deny with `403` and `retry_after_seconds` equal to the rounded-up remaining seconds.
4. The IP differs and `now >= locked_until`: persist the new IP with a new lock deadline, then allow.

An expired lock is not automatically renewed by continued access from the same IP. It is replaced only when a different IP successfully rebinds. Time comparisons use the service's clock in UTC; tests use an injectable clock.

Concurrent checks and updates are one critical operation. Two different IPs racing an empty or expired binding cannot both succeed.

## 9. Reverse Proxy Behavior

- Preserve the incoming HTTP method, filtered query, request body, and end-to-end headers.
- Remove hop-by-hop headers according to HTTP semantics.
- Set the upstream host correctly.
- Preserve client `Authorization` unless a configured fixed header replaces it.
- Apply configured fixed proxy headers after copying client headers, so configured values win.
- Add or maintain forwarding headers without trusting spoofed values from untrusted clients.
- Do not automatically follow upstream redirects inside the proxy.
- Stream upstream responses where possible rather than buffering entire bodies.
- Enforce the configured maximum request body size.
- Enforce a process-wide concurrent proxy-request budget, defaulting to 32. Acquire capacity after authentication and proxy authorization but before reading the body or binding the IP. If capacity is unavailable, return `503` without reading the body, changing lock state, or calling upstream; release capacity when dispatch finishes.
- Enforce response-header and whole-request upstream timeouts. A timeout before response headers are committed returns `504`. If the total timeout expires after a streaming response has started, terminate the stream; HTTP cannot replace the already committed status with `504`, and the client must treat the truncated response as failed.

The upstream target comes exclusively from the selected validated proxy configuration. No query parameter, header, or request body can override its scheme or authority.

## 10. Responses and Errors

Errors use JSON and `Content-Type: application/json`:

```json
{
  "code": "ip_locked",
  "message": "client IP is locked",
  "retry_after_seconds": 125
}
```

Expected statuses:

- `400`: malformed path, missing or duplicate control parameters, or invalid forwarding data from a trusted proxy.
- `401`: unknown account or invalid secret.
- `403`: account not authorized for proxy or conflicting IP during lock.
- `404`: authenticated request names an unknown proxy, or route does not exist.
- `413`: request body exceeds the configured limit.
- `502`: upstream connection or protocol failure.
- `504`: upstream timeout.
- `500`: state persistence failure or unexpected internal failure.
- `503`: the process-wide concurrent proxy-request budget is exhausted.

Internal errors do not expose filesystem paths, credentials, upstream secrets, or raw Go errors.

## 11. Operations and Security

- `GET /healthz` requires no authentication and returns only process readiness.
- Shutdown stops accepting new requests, allows active requests up to the configured deadline, and then exits.
- Logs are structured and include request ID, account ID when known, proxy ID when known, canonical client IP, decision, status, and duration.
- Logs never include the supplied secret, environment secret, injected secret header, request body, or unredacted raw query string.
- Secret comparison uses a constant-time operation.
- The deployment must restrict read access to YAML, environment variables, and the state file.
- Production deployment should use HTTPS, directly or through a configured trusted reverse proxy, because query credentials otherwise traverse in clear text.

## 12. Suggested Internal Boundaries

Keep the implementation small and owner-specific:

- `config`: load and strictly validate static YAML and referenced secrets.
- `state`: own the binding state machine, synchronization, and atomic JSON persistence.
- `clientip`: own trusted-proxy parsing and canonical client IP resolution.
- `proxy`: own authentication orchestration, request filtering, and reverse-proxy dispatch.
- `cmd/apitrust`: process startup, signals, and dependency wiring.

Static configuration must never be mutated to store runtime IPs. HTTP handlers must not write the state file directly; all binding decisions go through the state owner.

## 13. Verification and Acceptance

Automated tests must demonstrate:

1. Missing, duplicate, unknown, and invalid credentials produce the specified responses without calling upstream.
2. An account cannot use a proxy outside its allow-list.
3. First access binds and persists the canonical client IP for the account and proxy pair.
4. Same-IP access succeeds without extending a fixed lock window.
5. Different-IP access fails before expiry and reports a correct rounded-up retry delay.
6. Different-IP access after expiry rebinds and starts a new window.
7. Concurrent competing first binds or rebinds permit exactly one IP.
8. Restarting from the JSON file preserves active and expired binding semantics.
9. A state write failure prevents binding and prevents the upstream call.
10. Untrusted peers cannot spoof forwarding headers.
11. Trusted multi-hop proxy chains resolve the first untrusted client correctly for IPv4 and IPv6.
12. Authentication control parameters are absent upstream while ordinary query parameters remain.
13. Path prefixes, escaped paths, methods, request bodies, response streaming, headers, and configured header precedence are preserved as specified.
14. Upstream failure, pre-header timeout, and oversized bodies map to the expected statuses; a post-header streaming timeout terminates the stream without claiming that the committed status changed to `504`.
15. Logs and error bodies contain none of the configured or supplied secrets.
16. Invalid configuration and malformed state fail startup.
17. `go test ./...`, `go vet ./...`, and a race-enabled state/concurrency test pass.
18. Concurrent proxy requests cannot exceed the configured process-wide budget; an excess request returns `503` without body buffering, IP binding, or an upstream call, and capacity is released after completed and failed dispatches.

## 14. Compatibility and Evolution

This is a new project with no backward-compatibility obligation. Configuration and state formats should carry an explicit format version before the first release. Unknown future state versions fail closed.

Moving to multiple instances requires replacing the file-backed state owner with a shared atomic store; it must not be simulated with multiple processes writing the same JSON file.

## 15. Architecture Decision Signals

The following durable decisions should be evaluated for ADR recording after implementation verifies them:

- Static YAML and dynamic JSON have separate ownership.
- The lock key is `(account, proxy)` and uses a fixed, non-sliding window.
- Client IP resolution trusts forwarding data only across configured trusted hops.
- A file-backed state owner intentionally limits deployment to one process.

## 16. Design Evidence

### Task Intent

- Outcome: a secure, configurable Go API reverse proxy with credential-based selection and persistent IP locking.
- Success evidence: the acceptance suite in Section 13.
- Stop condition: single-instance executable, example configuration, documentation, and verification pass.
- Primary risks: credential leakage, IP spoofing, race-based lock bypass, restart bypass, SSRF, and ambiguous path forwarding.

### Baseline Usage

- Requirement source: user conversation dated `2026-07-17`.
- Existing project authority: none; workspace was empty.
- Product baseline: this design after user approval.
- Architecture baseline: Sections 4 through 12 after user approval.
- Decision: ready for final user review, then implementation planning.

### Impact Statement

- Affected layers: new process entrypoint, config, persistent state, client-IP trust boundary, HTTP authentication, and reverse proxy.
- Canonical owners: YAML for static policy; state package and JSON for runtime bindings.
- Compatibility: no existing consumers or persisted data.
- Architecture review: required because the design establishes public request behavior, source-of-truth boundaries, persistent state, and security trust boundaries.
