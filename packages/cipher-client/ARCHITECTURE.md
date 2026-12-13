# Cipher client architecture

`@legion/cipher-client` is the TypeScript half of this repository's one client of the secrets broker's RFC 8693 token exchange: a machine trades the platform identity it already holds, or the sign-in of a person who ran `agent-secrets login` on it, for a DPoP-bound access token, which Dispatch and the Envoy listener read back at the broker's introspection route.
It is a private workspace package, never published; `@legion/envoy-client` and claude-envoy import it, and the plugins inline it in their bundles.
This package has no `AGENTS.md`.

## Modules (paths under `src/`)

- `token-client.ts`: the exchange itself, which presents the subject token its platform gives (a `TokenSource`, `source.ts`), proves a key of its own with a DPoP proof, and is answered an access token bound to that key.

- The identity sources a machine trades, each read at the moment it is traded: `metadata-identity.ts`, `pool-identity.ts`, `person-identity.ts`, `projected-token.ts`, `github-actions-identity.ts`, and `device-login.ts` for a machine with no platform identity of its own.

- `signins.ts`: where a person's sign-in on this machine lives, and which person a session acts for.

- `dpop.ts`: the one RFC 9449 proof signer of this package.

- `wire.ts`: the names the exchange is spoken in.

- `broker-request.ts`: how a request to the broker is sent with its DPoP proof, and how its failure is worded.

## Dependency rules

- The Go half is `packages/envoy/internal/cipherclient`, and the modules here follow their Go counterparts: `dpop.ts` mirrors the signer of `packages/envoy/internal/dpopproof`, `wire.ts` the constants of `packages/envoy/internal/cipher/oauthwire`, and `pool-identity.ts`, `person-identity.ts` and `github-actions-identity.ts` are ports of the Go client's `PoolIdentity`, `PersonIdentity` and `GitHubActionsIdentity`.

- The two halves are held to one wire by the corpus in `packages/envoy/internal/cipherclient/testdata/wire.json`, which both suites replay.

- It depends on `@legion/contracts`, `jose` and `openid-client`.

## Component notes

- `.dispatch/architecture/broker-client.md` at the repository root: the broker token client.
