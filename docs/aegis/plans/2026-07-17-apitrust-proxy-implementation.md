# APITrust Proxy Implementation Plan

Date: `2026-07-17`
Status: `ready for execution`
ArchitectureReviewRequired: `yes`

## Goal

Implement the approved single-instance Go reverse proxy that authenticates an account and secret, authorizes a selected proxy, persists a fixed 30-minute IP lock for each `(account, proxy)` pair, resolves client IPs across explicitly trusted reverse proxies, and safely forwards requests to statically configured upstream APIs.

## Architecture

The executable in `cmd/apitrust` wires four owners. `internal/config` owns immutable YAML policy and environment-secret resolution. `internal/state` is the only owner of mutable binding state and atomic JSON persistence. `internal/clientip` owns the network trust boundary. `internal/proxy` owns HTTP request validation, authentication orchestration, and `httputil.ReverseProxy` dispatch. Dependencies point from the executable and HTTP layer toward these focused owners; neither configuration nor handlers directly mutate persisted state.

## Tech Stack

- Go `1.24` or the newest locally installed stable version supported by the environment.
- Go standard library for HTTP, reverse proxying, networking, JSON, logging, synchronization, and atomic file replacement.
- `gopkg.in/yaml.v3` as the sole runtime third-party dependency.
- `httptest` and the standard Go test framework for unit and integration coverage.

## Baseline And Authority Refs

- Approved product and architecture specification: `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`.
- Project governance: `docs/aegis/BASELINE-GOVERNANCE.md`.
- Existing implementation baseline: none; the workspace contains documentation only.

Baseline usage decision: continue. The approved design is both the requirement baseline and initial runtime-boundary authority. No ADR or legacy behavior constrains implementation.

## Requirement Ready Check

- Requirement source refs: approved design Sections 1 through 16.
- Goals and scope refs: Sections 1 and 2.
- User and scenario refs: Sections 3, 7, and 8.
- Requirement item refs: Sections 4 through 12.
- Acceptance refs: Section 13.
- Open blocker questions: none.
- Decision: `ready`.

## Compatibility Boundary

This is a new project with no existing API, configuration, binary, or persisted-state consumers. The first delivered formats are explicitly versioned. Unsupported versions and malformed state fail closed. Multi-process access to one state file, configuration hot reload, administrative APIs, and distributed state remain outside scope.

## TDD Route

- Mode: `off`.
- Decision: `skipped`.
- Strict authority: not applicable.
- Test posture: implement the minimum owner slice, then add focused post-change regression and integration coverage.
- Reason: Aegis TDD mode is off and the user did not request strict TDD.
- Verification: focused package tests after each slice, followed by full tests, race detector, vet, and executable smoke test.

## Change Necessity

- User-visible need: no runnable proxy exists in the empty workspace.
- No-change or non-code option: configuration and documentation alone cannot accept, validate, lock, persist, or forward HTTP requests.
- Why code is necessary: each approved behavior requires a running service and security-sensitive runtime enforcement.
- Minimum boundary: one Go module, one executable, and four focused internal owners.
- Decision: `code-change`.

## Existence And Architecture Checks

- New surfaces: executable plus `config`, `state`, `clientip`, and `proxy` packages.
- Existing reuse candidates: none; the workspace has no source code.
- Creation proof: each package owns a distinct independently testable trust or state boundary required by the approved design.
- Entropy impact: no adapter, fallback, duplicate owner, compatibility layer, management API, or storage abstraction is added.
- Decision: `add-with-proof`.
- Invariants: static policy never stores runtime IP state; only `state.Store` mutates bindings; only validated configuration supplies upstream authorities; forwarding headers influence identity only through `clientip.Resolver`.
- Higher-level simplification: use `httputil.ReverseProxy` rather than building HTTP forwarding manually; use one process-wide state store rather than per-handler persistence.
- Architecture verdict: aligned with the approved design.

## Files

Create:

- `go.mod`: module and YAML dependency.
- `cmd/apitrust/main.go`: flags, startup validation, dependency wiring, HTTP server, signals, and graceful shutdown.
- `internal/config/config.go`: types, strict YAML decoding, environment resolution, defaults, and validation.
- `internal/config/config_test.go`: valid and invalid configuration matrix.
- `internal/state/store.go`: versioned state model, load, lock transition, synchronized persistence, and injectable clock/write seam.
- `internal/state/store_test.go`: state-machine, persistence, restart, failure, and concurrency coverage.
- `internal/clientip/resolver.go`: direct-peer parsing, trusted CIDRs, forwarding-chain parsing, and address normalization.
- `internal/clientip/resolver_test.go`: spoofing, trusted-hop, malformed, IPv4, and IPv6 cases.
- `internal/proxy/handler.go`: routing, parameter extraction, auth, authorization, lock invocation, error JSON, and request logging.
- `internal/proxy/reverse_proxy.go`: safe target/path/query/header rewriting and upstream error mapping.
- `internal/proxy/handler_test.go`: end-to-end handler and upstream integration tests.
- `config.example.yaml`: safe deployable configuration example.
- `.gitignore`: runtime state, local configuration, binaries, and coverage output.
- `README.md`: configuration, running, request examples, IP semantics, deployment trust model, and verification.

Modify:

- `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`: retain approved status.
- `docs/aegis/INDEX.md`: index this plan.

## Complexity Budget

- Artifact class: new service with isolated owner files.
- Target source files: five production files across four packages plus entrypoint.
- Current pressure: zero source code.
- Projected pressure: moderate in `handler.go` and `store.go`; low elsewhere.
- Budget result: `within-budget` if HTTP rewriting remains separate from request orchestration.
- Better boundary: keep `reverse_proxy.go` separate; do not introduce generic repository, service, utility, or adapter layers.
- Recommendation: add the owner files listed above and split tests by owner.

## Execution Tasks

### Task 1: Bootstrap The Go Module And Static Configuration Owner

Files: create `go.mod`, `internal/config/config.go`, `internal/config/config_test.go`, `config.example.yaml`, and `.gitignore`.

Why: every later owner requires one validated immutable policy model; invalid secrets, proxy URLs, CIDRs, IDs, and limits must fail before the server listens.

Impact and compatibility: establishes configuration format version `1`; there is no prior format to preserve. Do not add permissive aliases or unknown-field fallback behavior.

Steps:

1. Initialize module `apitrust` and add `gopkg.in/yaml.v3` with `go mod init apitrust` followed by `go get gopkg.in/yaml.v3`.
2. Define `Config`, `ServerConfig`, `ParameterConfig`, `Account`, and `Proxy` with YAML tags matching the approved example. Store parsed durations, CIDRs, account lookup maps, and proxy lookup maps in unexported compiled fields or a separate returned `RuntimeConfig` so handlers do no reparsing.
3. Implement `Load(path string) (*Config, error)` using `yaml.Decoder.KnownFields(true)`, apply documented defaults, load plaintext account `secret` values, resolve `${ENV_NAME}` only in fixed proxy header values, and validate every condition from specification Section 4.
4. Parse proxy base URLs once. Reject non-HTTP schemes, user info, fragments, duplicate IDs, duplicate parameter names, invalid prefixes, unknown allowed proxies, empty environment values, and non-positive limits or durations.
5. Write `config.example.yaml` with version `1`, non-secret environment references, one account, one proxy, and comments that explain trusted proxy CIDRs.
6. Add table-driven tests using temporary YAML files and `t.Setenv`. Cover one valid configuration and each rejection category, including unknown YAML fields.
7. Run `go test ./internal/config` and expect success.

### Task 2: Implement The Persistent IP-Lock Owner

Files: create `internal/state/store.go` and `internal/state/store_test.go`.

Why: the lock transition and disk update must be one canonical atomic operation, or concurrent callers and restarts can bypass the security policy.

Impact and compatibility: establishes JSON state format version `1`; malformed or unsupported state is a startup error. The owner is intentionally process-local and file-backed.

Steps:

1. Define a versioned disk document and binding record containing canonical IP and UTC `locked_until`; encode pair keys without delimiter ambiguity by storing nested account and proxy maps.
2. Define `Store` with one mutex, state path, lock duration, current bindings, an injectable `now func() time.Time`, and a package-private persistence function seam usable to force test failures.
3. Implement `Open(path string, duration time.Duration) (*Store, error)`: missing file loads empty version `1`; malformed JSON, trailing data, invalid IP, invalid timestamp, and unsupported version fail.
4. Implement `Authorize(account, proxy string, ip netip.Addr) (Decision, error)` under one mutex. Apply exactly the four transitions from specification Section 8. Same IP returns allowed without persistence or deadline mutation. Locked conflicts return rounded-up retry seconds.
5. Persist changed state by ensuring the parent directory exists, creating a temporary file in the same directory, writing JSON, syncing, closing, renaming over the destination, and cleaning temporary files on every failure. Update in-memory state only after durable replacement succeeds.
6. Add deterministic tests with a fake clock for first bind, same-IP no renewal, conflict, exact expiry boundary, post-expiry rebind, restart, malformed files, unsupported versions, and write failure rollback.
7. Add a concurrent test that releases many goroutines with distinct IPs against an empty or expired key and proves only one IP wins while others are denied.
8. Run `go test ./internal/state` and `go test -race ./internal/state`; expect success and no race reports.

### Task 3: Implement Trusted Client-IP Resolution

Files: create `internal/clientip/resolver.go` and `internal/clientip/resolver_test.go`.

Why: binding to a spoofable forwarding header would make the lock ineffective, while ignoring trusted proxies would bind all users to the reverse proxy itself.

Impact and compatibility: establishes the first trust algorithm. No unconditional forwarding-header mode or compatibility fallback is permitted.

Steps:

1. Define `Resolver` from validated `[]netip.Prefix` and expose `Resolve(*http.Request) (netip.Addr, error)`.
2. Parse `RemoteAddr` with `net.SplitHostPort`, normalize addresses with `Unmap`, and immediately return the peer when it is outside trusted prefixes.
3. For a trusted peer, parse `Forwarded` `for=` values when present; otherwise parse all `X-Forwarded-For` values. Walk hops from right to left together with the direct peer and return the first untrusted address.
4. Use `X-Real-IP` only when neither chain header is present. Reject malformed, quoted-obfuscated, `unknown`, zone-qualified, or non-IP values instead of guessing.
5. Add table tests for untrusted spoof attempts, one and multiple trusted hops, all-trusted chains, malformed chains, IPv6 with ports/brackets, and IPv4-mapped IPv6 normalization.
6. Run `go test ./internal/clientip`; expect success.

### Task 4: Implement HTTP Authentication And Reverse Proxying

Files: create `internal/proxy/handler.go`, `internal/proxy/reverse_proxy.go`, and `internal/proxy/handler_test.go`.

Why: this slice delivers the external request contract while keeping state and trust decisions delegated to their canonical owners.

Impact and compatibility: establishes `/proxy/` and JSON error contracts. Control parameters are query-based by approved requirement and must be stripped before dispatch.

Steps:

1. Define a `Handler` constructor that receives compiled immutable config, `clientip.Resolver`, `state.Store`, logger, and HTTP transport. Do not let it open files or read environment variables.
2. Register exact `/healthz` handling and prefix proxy routing. Reject malformed paths and require exactly one non-empty value for each configured control parameter.
3. Authenticate unknown and known accounts with equal-length constant-time comparison inputs and return one generic `401`. Check the selected proxy only after authentication; apply `404` and `403` without leaking data to unauthenticated callers.
4. Resolve IP and invoke the state owner before constructing any upstream request. Map lock conflicts to `403` JSON with `retry_after_seconds`; map persistence errors to sanitized `500`.
5. Clone and filter the query without mutating the inbound request. Build one `httputil.ReverseProxy` per configured proxy using `Rewrite`, join escaped base and request paths correctly, set target scheme/host, remove hop-by-hop fields through standard proxy behavior, preserve ordinary end-to-end headers, and apply configured headers last.
6. Ensure forwarded headers are regenerated from the resolved canonical client identity rather than copied from untrusted input. Prevent every request-controlled value from changing upstream scheme or authority.
7. Limit request bodies with an early `Content-Length` check plus a streaming hard limit. Return `413` without calling upstream when exceeded.
8. Configure transport response-header timeout and a per-request total upstream timeout. Map proxy transport errors to `502` and deadline expiry to `504`, with sanitized JSON bodies.
9. Add structured `slog` records with request ID, account/proxy when known, client IP, decision, HTTP status, and duration. Never log raw URL/query, request body, secret, or injected header values.
10. Add `httptest` integration coverage for every acceptance item involving status codes, no-upstream-on-denial, method/body/path/query preservation, control-parameter stripping, fixed-header precedence, auth-header preservation, streaming, timeout, upstream failure, body limit, health, and secret absence from captured logs.
11. Run `go test ./internal/proxy`; expect success.

### Task 5: Wire The Executable And Operational Lifecycle

Files: create `cmd/apitrust/main.go` and extend `README.md` after creating it.

Why: the package owners need one production entrypoint with fail-fast startup, bounded HTTP behavior, and graceful process lifecycle.

Impact and compatibility: establishes CLI invocation `apitrust -config <path>`; no previous CLI exists.

Steps:

1. Implement a `-config` flag defaulting to `config.yaml`, load configuration, open state, compile the resolver, build the handler, and construct `http.Server` with safe header/read/write/idle timeouts aligned with streaming requirements.
2. Listen only after every dependency validates. Report startup failures without printing resolved secrets or full injected headers.
3. Handle `SIGINT` and `SIGTERM`, invoke `Server.Shutdown` with the configured deadline, and return a non-zero exit status on startup or unexpected serve failures.
4. Add a small injectable `run` function or dependency seam so lifecycle configuration and startup failure can be tested without spawning a subprocess when practical.
5. Run `go test ./cmd/apitrust` if entrypoint tests are added, then `go build ./cmd/apitrust`; expect a successful build.

### Task 6: Complete User Documentation And End-To-End Verification

Files: create or finalize `README.md`; modify no behavior unless verification exposes a specification defect or implementation drift.

Why: operators must understand credential handling, trusted proxies, state persistence, and the single-instance restriction to deploy safely.

Impact and compatibility: documentation describes only implemented behavior; it must not promise multi-instance operation, hot reload, or management APIs.

Steps:

1. Document prerequisites, build command, environment variables, configuration fields, start command, curl examples, response errors, fixed lock-window examples, trusted proxy algorithm, HTTPS requirement, state backup/permissions, health checks, and graceful shutdown.
2. Explicitly warn that query credentials may appear in external proxy access logs unless those logs redact the configured secret parameter.
3. Run `gofmt -w cmd internal`.
4. Run `go mod tidy` and inspect that only the YAML dependency and its transitive test metadata remain.
5. Run `go test ./...` and expect all packages to pass.
6. Run `go test -race ./...` and expect all packages to pass without races.
7. Run `go vet ./...` and expect no findings.
8. Run `go build ./cmd/apitrust` and expect a successful executable build.
9. Start an `httptest`-backed or local disposable upstream smoke scenario and demonstrate one successful proxied request, one locked conflicting IP, and state preservation after reopening the store.
10. Compare implementation and README against all 18 acceptance items in the approved design and record any intentionally unverified environmental behavior rather than claiming it passed.

### Task 7: Architecture And Security Completion Review

Files: inspect all source, tests, README, approved spec, and this plan; create ADR files only if implementation evidence confirms the durable decisions and recording them adds value.

Why: the work establishes security trust boundaries, persistent state ownership, and a public request contract that require final drift review.

Impact and compatibility: review cannot silently change approved behavior. Any design defect returns to the specification; implementation drift is repaired in source.

Steps:

1. Review ownership integrity: configuration is immutable, state has one writer owner, client IP has one resolver owner, and HTTP dispatch has no persistence logic.
2. Review security: SSRF authority cannot be request-controlled; credentials are stripped and never logged; forwarding spoofing fails; configured fixed headers win; state write failure fails closed.
3. Review persistence: no in-memory update precedes a failed disk commit; malformed and future versions fail startup; multi-process support is not implied.
4. Review contract and complexity: error statuses match the spec, path joining is covered, no unnecessary repository/interface/factory layer exists, and no fallback behavior was introduced.
5. Run the final command set again after any review edits: `gofmt -w cmd internal`, `go test ./...`, `go test -race ./...`, `go vet ./...`, and `go build ./cmd/apitrust`.
6. Evaluate ADR signals for static/dynamic source separation, fixed-window pair lock, trusted-hop resolution, and single-process file state. Record only decisions confirmed by implementation and update `docs/aegis/INDEX.md` if ADRs are created.

## Plan Pressure Test

- Owner, contract, retirement: each mutable or trust-sensitive behavior has one owner; no old implementation exists to retire.
- Architecture integrity: standard-library proxying is reused, and no duplicate persistence or URL-selection path is planned.
- Verification scope: unit, integration, race, vet, build, smoke, and acceptance readback cover the approved risks.
- Task executability: each task names exact files, behavior, and focused commands.
- Pressure result: `proceed`.

## Execution Readiness View

- Intent Lock: implement only the approved single-instance Go API proxy.
- Scope Fence: no distributed state, admin UI/API, hot reload, quotas, billing, or embedded TLS management.
- Baseline Lock: approved design and baseline governance listed above.
- Approved Behavior: query credential contract, per-account/proxy authorization, fixed non-sliding IP lock, trusted-hop resolution, filtered full reverse proxy.
- Owner Constraints: YAML owns static policy; `state.Store` owns all bindings; `clientip.Resolver` owns forwarded-header trust; configured proxies alone own upstream authority.
- Compatibility Boundary: new versioned formats with no legacy compatibility paths.
- Retirement Boundary: none initially; reject accidental fallbacks or duplicate owners during review.
- Task Batches: configuration; state; IP resolution; HTTP proxy; executable; docs/verification; completion review.
- Test Obligations: all 18 acceptance groups plus full race, vet, and build checks.
- Review Gates: focused tests after each owner, then final architecture/security review.
- Drift Rule: correct implementation drift against the approved spec; stop for user review if the spec itself must change.
- Evidence Required Before Completion: fresh successful output from full tests, race detector, vet, build, and acceptance mapping.
- Advisory Boundary: this view guides execution and is not independent completion authority.

## Risks And Mitigations

- Windows atomic replacement semantics may differ when replacing an existing file. Verify the chosen standard-library rename strategy on the active platform; if replacement requires removing the destination, do not create a lock-loss window. Prefer a safe platform-supported replacement or fail closed and document the supported state filesystem behavior.
- Query credentials can leak through infrastructure access logs before reaching APITrust. README must require HTTPS and upstream ingress-log redaction; application logging alone cannot eliminate that external risk.
- Path escaping and forwarding-chain parsing have subtle edge cases. Keep both in focused owner functions with table-driven and integration tests rather than ad hoc handler branches.
- Whole-request timeouts can conflict with legitimate streaming APIs. Implement the approved timeout, document it, and ensure streaming tests verify expected behavior within the configured window.

## Retirement And Rollback

There are no old code paths or schemas to retire. During implementation, do not retain experimental storage, duplicate IP parsing, or alternate request contracts. Before first release, rollback consists of stopping the new binary and restoring the prior state file backup; configuration and state version checks prevent silently consuming incompatible future data. A future distributed deployment must replace, not wrap or concurrently share, the JSON state owner.
