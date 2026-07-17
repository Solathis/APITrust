# APITrust Proxy Execution Intent

## Outcome

Implement the approved APITrust proxy design through the seven tasks in the implementation plan.

## Scope And Non-goals

- Scope: single-instance Go service, versioned YAML configuration, versioned JSON IP-lock state, trusted client-IP resolution, reverse proxy, documentation, and verification.
- Non-goals: distributed state, multi-instance operation, admin UI/API, hot reload, billing, quotas, and embedded TLS management.

## Baseline Read Set

- `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`
- `docs/aegis/plans/2026-07-17-apitrust-proxy-implementation.md`
- `docs/aegis/BASELINE-GOVERNANCE.md`

All required refs were acknowledged before execution. No baseline refs are missing.

## Impact

The work creates the process entrypoint and four canonical owners: immutable configuration, persistent binding state, trusted client-IP resolution, and HTTP proxy orchestration. Architecture review remains required.

## Execution Readiness

- Intent lock: implement the approved design without widening product scope.
- Scope fence: preserve all listed non-goals.
- Owner constraints: YAML owns policy; state package owns bindings; client-IP package owns trust parsing; configured targets alone own upstream authority.
- Compatibility: new versioned formats; no legacy fallback.
- Review gates: spec compliance then code quality after every task.
- Evidence: focused tests per task and full test, race, vet, build, smoke, and acceptance review before completion.
- Drift rule: repair implementation drift; pause if approved design must change.
