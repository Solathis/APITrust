# Plaintext Account Secret Implementation Plan

## Goal

Replace `accounts[].secret_env` with required plaintext `accounts[].secret` as the only account-secret source.

## Architecture

The existing YAML configuration loader remains the canonical owner. It decodes the plaintext value into the immutable runtime `Account`; request authentication remains unchanged.

## Tech Stack

Go 1.24+, `gopkg.in/yaml.v3`, Go test.

## Baseline/Authority Refs

- `docs/aegis/specs/2026-07-17-apitrust-proxy-design.md`
- User-approved decision on 2026-07-18: support only `secret`, with no `secret_env` compatibility.

## Compatibility Boundary

This is an intentional breaking configuration change. Existing `secret_env` configurations must fail strict YAML decoding. Proxy routing, authentication comparison, authorization, IP locking, and state persistence remain unchanged.

## TDD Route

- Mode: off
- Decision: skipped
- Strict authority: not applicable
- Test posture: post-change regression
- Reason: the user did not request strict TDD.
- Verification: focused config tests followed by `go test ./...` and a lingering-reference scan.

## Change Necessity

A documentation-only change cannot make the loader accept plaintext account secrets. The minimum source boundary is `internal/config/config.go`, with matching fixtures, examples, and contract documentation.

## Tasks

1. Change `diskAccount` and `Account` in `internal/config/config.go` to use only `secret`; reject empty values and remove the obsolete accessor.
2. Update Go test fixtures to use literal account secrets, retain header environment interpolation coverage, and verify `secret_env` is rejected as unknown.
3. Update `config.example.yaml`, local `config.yaml`, README, design specification, and original implementation plan to describe the new single source.
4. Run `gofmt`, focused config tests, all tests, build, and a repository scan proving maintained code/config/docs no longer advertise `secret_env`.

## Risks And Retirement

- Plaintext secrets may be exposed through config files, backups, or source control; documentation must require sensitive-file handling and keep local `config.yaml` ignored.
- Old path: `secret_env`, environment lookup, and `Account.SecretEnv()`.
- Retirement path: delete-first. No compatibility branch is retained.
- No live or persisted state is deleted or migrated.
