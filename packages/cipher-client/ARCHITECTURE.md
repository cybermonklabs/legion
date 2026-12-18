# Cipher client architecture

`@legion/cipher-client` is the TypeScript half of this repository's one client of the secrets broker's RFC 8693 token exchange.
A machine trades an identity it already holds, its platform identity or the sign-in of a person who ran `agent-secrets login` on it, for a DPoP-bound access token, which Dispatch and the Envoy listener read back at the broker's introspection route.
`@legion/envoy-client` and claude-envoy import it; the Go half is `packages/envoy/internal/cipherclient`.
This package has no `AGENTS.md` or `README.md`.

## Parts

- The exchange: presents a subject token, proves a key of its own, and renews the token in hand.

- Identity sources: a pod's projected token, a Compute Engine machine's metadata token, a workload identity pool, a GitHub Actions run, a person's sign-in, a device login for a machine with no platform identity, and a box's enrollment for a session in an enrolled container.

- Sign-ins: where a person's sign-in on this machine lives, and which person a session acts for.

- Proof: the one RFC 9449 signer.

- Wire names and environment: the names the exchange is spoken in, and the variables a deployment sets, which the Go client reads too, apart from the device login's file and `PERSON_SIGNIN_TRADE`, so a deployment writes one set of values.

It depends on `@legion/contracts`, `jose` and `openid-client`.

## Invariants

- Both halves replay one wire corpus, `packages/envoy/internal/cipherclient/testdata/wire.json`: the whole of what a request carries and what a client may read from an answer.
  So a field one client starts to send or read fails its own suite, and a field added to the corpus fails the other client's until it follows.
  The signer mirrors `packages/envoy/internal/dpopproof`, the wire names `packages/envoy/internal/cipher/oauthwire`, and the pool, person and GitHub Actions sources port the Go client's.

- Each identity source is read at the moment it is traded, never once at start: the grant issues no refresh token, so a renewal trades a fresh subject token.

- Only the public half of a DPoP key leaves the signer, except in a device login, which writes its key into the login's own file.

- This package reads a person's sign-in records and never writes one; the Go client is their only writer.

- Every request this package sends to the broker goes through one module (`src/broker-request.ts`), which attaches the DPoP proof a request needs and words a failed request one way.

## Decisions

- The device login and a box's enrollment are the identity sources the Go client has no counterpart of.
  The device login makes the login the Go helper makes, so a machine with no Go binary and no systemd can make one.
  A box's enrollment is the one identity a box's session can trade under its own name, which the broker holds for the person whose launcher credential enrolled the box; no Go tool runs as a box's session.

- The metadata source never uses `fetch` or a global agent: those can follow proxy variables, and a proxy would be handed the machine's identity token.

## Build and deploy

It is private and never published, and has no build of its own: the plugins inline it in their bundles.
`bun run test` runs its suite under the row-deadline preload; Bazel gives it the Go corpora it replays (`BUILD.bazel`).

## Where to start

- `src/token-client.ts`: the exchange and its renewal.

- `src/environment.ts`: how a client is built from the deployment's variables.

- `packages/envoy/internal/cipherclient/testdata/wire.json`: the wire both halves keep.

## Component notes

- `.dispatch/architecture/broker-client.md` at the repository root: the broker token client.
