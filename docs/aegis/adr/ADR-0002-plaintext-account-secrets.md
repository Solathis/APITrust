# ADR-0002: Plaintext Account Secrets In Static Configuration

- Status: Accepted
- Date: 2026-07-18

## Context

APITrust account credentials previously named an environment variable through `accounts[].secret_env`. Deployment for the intended local proxy scenario requires credentials to be directly editable with the account definition and one unambiguous source per account.

## Decision

- `accounts[].secret` is the only account-secret source and must be non-empty.
- Account-secret environment lookup and `accounts[].secret_env` are removed without a compatibility path.
- Strict YAML decoding rejects configurations that still use the retired field.
- Configuration files are secret-bearing artifacts and must be excluded from source control, backups and access must be controlled, and production transport must still use HTTPS.

## Alternatives Considered

- Keep environment-only `secret_env`: safer separation from the configuration file, but rejected because it does not satisfy direct account configuration.
- Support both fields: rejected because it creates duplicate credential sources, precedence rules, and long-term compatibility surface.

## Consequences

- Account setup and secret rotation require editing the YAML and restarting APITrust.
- Anyone who can read the YAML can read account credentials; filesystem permissions and configuration handling become part of the credential boundary.
- Existing `secret_env` configurations fail startup and must be rewritten.

## Baseline Sync

`docs/aegis/specs/2026-07-17-apitrust-proxy-design.md` and `README.md` now describe `accounts[].secret` as the current contract. Runtime state ownership and all decisions in ADR-0001 remain unchanged.
