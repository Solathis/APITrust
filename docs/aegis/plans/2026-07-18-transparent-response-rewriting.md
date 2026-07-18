# Transparent Response Rewriting Implementation Plan

## Goal

Keep same-upstream redirects and cookies usable through APITrust by rewriting response `Location` and `Set-Cookie` headers while preserving external redirects.

## Architecture

The existing `httputil.ReverseProxy` remains the sole proxy owner. Request authentication metadata is carried in the existing per-request dispatch context, and `ModifyResponse` rewrites only response headers associated with that request.

## Tech Stack

Go 1.24+, `net/http`, `net/http/httputil`, `net/url`, Go test.

## Baseline/Authority Refs

- `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`
- User-approved transparent response design in the 2026-07-18 conversation.

## Compatibility Boundary

- Relative and configured-upstream absolute redirects are mapped back through `server.proxy_prefix` with the authenticated control parameters.
- Redirects to any other origin remain unchanged and never receive APITrust credentials.
- Upstream cookie domains are removed and cookie paths are mapped under the proxy route.
- Status, body, ordinary headers, request authentication, authorization, IP locking, and concurrency remain unchanged.

## TDD Route

- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: post-change regression
- Reason: strict TDD was not requested.
- Verification: focused proxy regression tests, full test suite, build, and live redirect reproduction.

## Change Necessity

Client configuration cannot safely preserve an upstream-relative redirect through the APITrust route because the upstream does not know the public proxy prefix or control parameters. The minimum source boundary is the existing reverse proxy response hook plus request dispatch metadata.

## Tasks

1. Extend dispatch metadata with the authenticated control values needed to construct same-origin proxy redirects.
2. Add `ModifyResponse` in `internal/proxy/reverse_proxy.go` to rewrite representable same-upstream `Location` values and parse/rewrite `Set-Cookie` domain/path attributes.
3. Add regression coverage for relative, same-origin absolute, external, malformed, query/fragment, duplicate-control-parameter, and cookie responses.
4. Document the response rewriting and its query-string credential exposure boundary.
5. Run `gofmt`, `go test ./internal/proxy`, `go test ./...`, `go build`, restart the service, and reproduce the original `--location` path without APITrust `route not found`.

## Risks And Retirement

- Rewritten redirect URLs contain the current query-string account secret by contract; external origins are excluded to prevent third-party disclosure.
- No fallback or second proxy owner is introduced.
- The old pass-through behavior for same-upstream redirects and cookie scope is intentionally retired; external redirect pass-through remains active.
