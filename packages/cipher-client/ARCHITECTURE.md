# Cipher client architecture

`@legion/cipher-client` is the TypeScript half of the broker's token client.
A machine can exchange an identity it already holds for a DPoP-bound access token, or present a token that its session runtime has already obtained.
`@legion/envoy-client` and claude-envoy import it; the Go half is `packages/envoy/internal/cipherclient`.
This package has no `AGENTS.md` or `README.md`.

## Parts

- The exchange: presents a subject token, proves a key of its own, and renews the token in hand.

- Identity sources: a pod's projected token, a Compute Engine machine's metadata token, a workload identity pool, a GitHub Actions run, a person's sign-in, and a device login for a machine with no platform identity.

- The token file: the session runtime alone exchanges and renews the token.
  The client opens the file at each use and proves the session key, so it observes a replacement made with rename and never trades for a missing or expired token.

- Sign-ins: where a person's sign-in on this machine lives, which person a session acts for, the sign-in client that renews it, which the environment names or else the machine's settings file `~/.config/agent-secrets/config` (`src/settings-file.ts`), read as `agent-secrets` reads it, and when a sign-in this machine cannot renew is passed over for the machine's own identity.

- Proof: the one RFC 9449 signer, which also signs the broker's own session proof.

- Wire names and environment: the names the exchange is spoken in, and the variables a deployment sets, which the Go client reads too, apart from the device login's file and `PERSON_SIGNIN_TRADE`, so a deployment writes one set of values.

It depends on `@legion/contracts`, `jose` and `openid-client`.

## Invariants

- Both halves replay one wire corpus, `packages/envoy/internal/cipherclient/testdata/wire.json`: the whole of what a request carries and what a client may read from an answer.
  So a field one client starts to send or read fails its own suite, and a field added to the corpus fails the other client's until it follows.
  The signer mirrors `packages/envoy/internal/dpopproof`, the wire names `packages/envoy/internal/cipher/oauthwire`, and the pool, person and GitHub Actions sources port the Go client's.

- Each exchange identity is read when it is traded, not once at start, because the grant issues no refresh token.
  A token-file session takes no part in the exchange or its renewal loop.

- Only the public half of a DPoP key leaves the signer, except in a device login, which writes its key into the login's own file.

- This package reads a person's sign-in records and never writes one; the Go client is their only writer.

- Every OAuth request this package sends to the broker goes through one module (`src/broker-request.ts`), which attaches the DPoP proof a request needs and words a failed request one way.
  The one other request, the pass-over check's `GET /v1/enrollments/self` under a session proof, is `src/signin-pass-over.ts`'s, and its refusal names the check, the status and a code of the broker's form, never the broker's text.

## Decisions

- The device login is the one identity source the Go client has no counterpart of.
  It makes the login the Go helper makes, so a machine with no Go binary and no systemd can make one.

- The metadata source never uses `fetch` or a global agent: those can follow proxy variables, and a proxy would be handed the machine's identity token.

- A sign-in this machine cannot renew (no sign-in client, or another one than the person's) is passed over once it holds no live enrollment, and the machine trades as itself, as the Go `agent-secrets` chain does.
  Any answer of the broker but live or not live stops the trade, so a session never acts as the machine where the person's sign-in may still serve.

- The token client trades again once half a token's life has passed, as the Go client does, and `testdata/renewal.json` holds both to that rule.
  On a machine whose name lookups stall for minutes, half a life leaves the retry loop the other half to renew in, where the renewal at five minutes before the expiry left it five minutes.
  While that token is live, the loop's waits are at most half of what is left of it and at least a second, unless a 503's `Retry-After` asks for longer: after a failed trade, the next lands before the token lapses where that wait and a trade the broker answers both fit in what the token has left (`#retried`).

- The retry loop's trade sends its form as a stream of the form's bytes, framed by their length, because Bun reads a stream body only once the connection is open and the request's headers are written.
  The stream pulls only when read, so a trade that runs out of time says whether the runtime began reading its body, and names an answer that never came back only where it did.

- The trade loop goes on only while a caller holds it (`SharedWork`).
  A caller that names an operation (`BrokerOperation`), such as a `dispatch` command under its `--deadline-at`, holds it until the operation ends, and a caller that names none holds it for as long as it runs; an operation that has already ended starts no trade.
  Once every operation holding it has ended and no caller without one has joined, the loop's trade and pause are asked to stop, and the operation that let go last is handed the loop's settlement (`owe`), which resolves once every step the loop started has ended.
  So the command that owned the work waits for it without looking it up again in a process-wide cache, and never waits for work another caller still holds.
  A step that takes no signal or cannot stop once begun, such as a key import or the signing of a proof (WebCrypto), finishes inside that settlement with no bound of its own.
  `brokerTokenClient` takes a signal that ends the making of a client the same way: its wait for an enrollment, its reads and its check of a sign-in stop at their next step once the signal aborts, while a device login's reads take none.

## Build and deploy

It is private and never published, and has no build of its own: the plugins inline it in their bundles.
`bun run test` runs its suite under the row-deadline preload; Bazel gives it the Go corpora it replays (`BUILD.bazel`).

## Where to start

- `src/token-client.ts`: the exchange and its renewal.

- `src/environment.ts`: how a client is built from the deployment's variables.

- `packages/envoy/internal/cipherclient/testdata/wire.json`: the wire both halves keep.

## Component notes

- `.dispatch/architecture/broker-client.md` at the repository root: the broker token client.
