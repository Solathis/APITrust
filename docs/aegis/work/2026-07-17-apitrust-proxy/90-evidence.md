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
- Resolved cleanup: unused `dispatch.host` was removed. Residual nonblocking evidence gap: the concurrent cached-proxy test could use a stronger upstream overlap barrier.

## Task 5 - Executable Lifecycle

- Files: `cmd/apitrust/main.go`, `cmd/apitrust/main_test.go`; shared transport correction in `internal/proxy`.
- Full tests, race detector, vet, and Windows build: passed.
- Fail-before-listen, health/cancel shutdown, unexpected Serve failure, server timeout fields, transport sharing, and cleanup tests: passed.
- Specification review: passed.
- Code-quality review: passed.
- Drift: aligned; one executable lifecycle owner, one shared upstream transport, no hot reload/TLS/daemon compatibility surface.
- Residual nonblocking evidence gap: shutdown deadline forced-close branch lacks a deterministic blocked-handler test; `-h` currently exits successfully without displaying help.

## Task 6 - Documentation And End-To-End Verification

- Status: specification review, README audit, and quality review passed.
- Files: `README.md`; acceptance evidence additions in `internal/proxy/handler_test.go`; Task 6 count correction in the implementation plan.
- Process smoke used only `%LOCALAPPDATA%\Temp\opencode\apitrust-task6` for the disposable binary, upstream, configuration, state, logs, and secrets; no temporary secret was written into the repository.
- Smoke result: `GET /healthz` returned `200` with `ok`; a request through the built APITrust process returned `200` from the disposable local upstream.
- Smoke forwarding evidence: `/proxy/item` joined the configured `/base` path as `/base/item`; ordinary query `ordinary=kept` remained; `account`, `secret`, and `proxy` were removed; the configured fixed header reached the upstream.
- Smoke persistence and redaction evidence: state JSON was version `1`, contained the canonical `127.0.0.1` binding, and contained neither account nor fixed-header secret; the structured process log contained neither secret.
- The first smoke orchestration reached APITrust health before the disposable Python upstream was listening and therefore returned `502`. This was a test-harness readiness race, not a product edit; the smoke was rerun with an explicit upstream readiness probe and passed. Both processes were stopped and both ports were verified released.
- Fresh restart/lock process smoke build command: `go build -o %LOCALAPPDATA%\Temp\opencode\apitrust-task6-restart.exe ./cmd/apitrust`. The binary, generated config, state, logs, and upstream capture all remained under the approved OS temp directory; configuration referenced environment-variable names and did not contain either actual smoke secret.
- Bounded reproducible smoke procedure: bind a disposable loopback upstream to port `0` and record its assigned port; reserve a second available loopback port for APITrust; generate a temp config pointing at those ports and a temp state path, with `trusted_proxies: ["127.0.0.1/32"]`, a 30-minute lock, one account/proxy authorization, and environment references for account and fixed-header secrets. Set both secrets only in the child-process environment, launch the upstream, then launch the temp APITrust binary with `-config <temp-config>` and poll `GET /healthz` until `200 ok`.
- Bounded request/restart assertions: send the authenticated proxy request with strict `X-Forwarded-For: 198.51.100.10`, assert `200`, one upstream capture, joined path, ordinary-query retention, control-query removal, fixed-header injection, and a v1 state binding. Save `locked_until`; send the same request with `X-Forwarded-For: 198.51.100.11`, assert `403` JSON `ip_locked` and unchanged upstream count. Send a console control event and assert exit `0`; restart the same binary/config/state, wait for health, repeat A then B, assert A is `200`, `locked_until` is unchanged, B is `403 ip_locked`, and the final upstream count is exactly two.
- Bounded cleanup/readback: gracefully stop the second APITrust process, stop the upstream, bind both ports again to prove release, then scan both APITrust logs and state JSON for both secrets. Scan upstream capture separately: it must contain the configured fixed-header secret on allowed requests, but must not contain the account secret or `account`, `secret`, or `proxy` query parameters. Record only statuses, counts, paths, and redacted scan outcomes.
- Fresh restart/lock smoke used dynamically allocated loopback ports and `trusted_proxies: ["127.0.0.1/32"]`. APITrust health returned `200 ok` before each request sequence. No orchestration failure occurred in this fresh run.
- First process: strict valid `X-Forwarded-For` client A returned `200`, joined `/base` with `/item`, retained `ordinary=kept`, stripped `account`/`secret`/`proxy`, injected the configured fixed upstream header, and created the v1 state binding. Client B on the same account/proxy then returned `403` JSON with `code: ip_locked`; upstream capture count remained exactly `1`.
- Restart persistence: APITrust was gracefully stopped with a Windows console control event and exited `0`, then the same binary/config/state JSON was restarted. Client A returned `200`; the persisted `locked_until` string was byte-for-byte unchanged, proving same-IP access did not renew the deadline. Client B again returned `403 ip_locked`; upstream capture count remained exactly `2`, accounting only for the two allowed A requests.
- Final cleanup and secret boundary: the second APITrust process also exited `0` through graceful shutdown; the disposable upstream stopped; both dynamically allocated ports were successfully rebound. Combined APITrust logs and state JSON contained neither account secret nor fixed-header secret. Upstream capture necessarily contained the configured fixed-header secret on both allowed requests, but contained neither the account secret nor `account`, `secret`, or `proxy` query parameters.
- Acceptance summary: all 18 approved acceptance items are mapped to exact owner tests or process smoke evidence. Focused additions cover capacity release after failed/timeout dispatch, representative handler-error redaction, hop-by-hop removal, and duplicate control parameters.
- Acceptance 1, request shape and credentials: `TestDeniedRequestsNeverCallUpstream` and `TestProcessingPrecedenceAndOversizeDoesNotBind` cover missing, duplicate account/secret/proxy, unknown account, and invalid secret without upstream calls.
- Acceptance 2, proxy authorization: `TestDeniedRequestsNeverCallUpstream/forbidden_proxy`.
- Acceptance 3, first canonical bind and persistence: `TestAuthorizeTransitionsAndPersistence`, supplemented by the process-smoke v1 state readback.
- Acceptance 4, same-IP fixed window without renewal: `TestAuthorizeTransitionsAndPersistence`.
- Acceptance 5, pre-expiry conflict and rounded retry: `TestAuthorizeTransitionsAndPersistence` and `TestTrustedForwardingAndIPLock`.
- Acceptance 6, post-expiry rebind and new window: `TestAuthorizeTransitionsAndPersistence` and `TestReopenActiveAndExpiredBindings`.
- Acceptance 7, concurrent first/expired bind has one winner: `TestConcurrentDistinctIPFirstBindAndExpiredRebind`, including race-detector execution.
- Acceptance 8, restart preserves active and expired semantics: `TestReopenActiveAndExpiredBindings`.
- Acceptance 9, persistence failure prevents bind/upstream: `TestPersistenceFailureLeavesMemoryAndDiskUnchanged`, `TestPersistenceStageOutcomes`, and `TestStatePersistenceFailureIsSanitizedAndFailClosed`.
- Acceptance 10, untrusted forwarding spoof resistance: `TestResolveTrustAndChainSelection` and `TestProxyPreservesAndFiltersRequest`.
- Acceptance 11, trusted IPv4/IPv6 multi-hop selection: `TestResolveTrustAndChainSelection`, `TestNewPrefixNormalizationBoundaries`, and `TestResolveRejectsMalformedForwardingFromTrustedPeer`.
- Acceptance 12, control-query stripping and ordinary-query preservation: `TestProxyPreservesAndFiltersRequest`, supplemented by process smoke.
- Acceptance 13, method/path/escape/body/stream/header preservation and precedence: `TestProxyPreservesAndFiltersRequest`, `TestRejectsDotSegmentsAfterOneDecode`, `TestClientAuthorizationPreservedWithoutFixedOverride`, `TestStreamingResponseAndLogRedaction`, and `TestCachedReverseProxyConcurrentRequestsDoNotContaminate`.
- Acceptance 14, upstream errors/timeouts/body limits/stream truncation: `TestUpstreamFailureAndTimeout`, `TestDeniedRequestsNeverCallUpstream`, `TestProcessingPrecedenceAndOversizeDoesNotBind`, and `TestOversizedBoundedReadRestoresInboundBody`.
- Acceptance 15, secret-free logs and errors: `TestStreamingResponseAndLogRedaction`, `TestStatePersistenceFailureIsSanitizedAndFailClosed`, `TestHandlerGeneratedErrorsAreSanitized`, `TestFormattingRedactsSecretsForAllGoFormats`, and process log/state scans.
- Acceptance 16, invalid config/state fail startup: `TestLoadRejectsInvalidConfiguration`, `TestLoadRejectsExplicitNulls`, `TestLoadRejectsTrailingDocument`, `TestOpenRejectsInvalidState`, and `TestStartupFailuresOccurBeforeListen`.
- Acceptance 17, full verification commands: fresh full test, full race, vet, tidy diff, and the previously recorded temporary executable build/process smoke.
- Acceptance 18, process-wide request budget and release: `TestConcurrentRequestBudgetFailsClosedAndReleases` and `TestConcurrentRequestBudgetReleasesAfterTransportFailure` cover overload without body read/bind/upstream and release after success, transport failure, and pre-header timeout.
- Evidence commands for Task 6: `gofmt`, `go test -count=1 ./internal/proxy`, `go test -count=1 ./...`, `go test -race -count=1 ./...`, `go vet ./...`, and `go mod tidy -diff`.
- Environmental behavior not claimed by local automation: production TLS termination, ingress/Nginx/CDN query redaction, Windows service-account ACLs, Unix effective permissions, and target production filesystem durability semantics.

## Task 7 - Architecture, Security, and Final Review

- Final independent code review: PASS. The review found no blocking ownership, persistence, forwarding-trust, request-controlled upstream authority, credential-boundary, or unnecessary-complexity issue at `HEAD` `61ca0a7`.
- ADR disposition: create `docs/aegis/adr/ADR-0001-single-instance-trust-and-state-boundaries.md` with status Accepted and index it. The approved design remains the current product and architecture baseline, is cited unchanged, and requires no duplicate baseline snapshot.
- Security review transparency: dedicated security subagent attempts returned no report and are not claimed as passed. Security evidence instead consists of the final independent code review attack-surface assessment, per-task security-sensitive reviews and tests, the race suite, sanitization tests, and process smoke.
- Residual deployment caveats remain: production TLS termination, ingress query redaction, filesystem and service-account permissions, trusted-proxy CIDR accuracy, single-process JSON ownership, and target-filesystem durability require deployment-specific validation.
- Status: Task 7 remains active pending architecture review and final verification. This evidence and the ADR are advisory and do not grant completion authority.
