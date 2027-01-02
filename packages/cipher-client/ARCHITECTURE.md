# Cipher client architecture

`@legion/cipher-client` is the TypeScript half of the broker's token client.
A machine can exchange an identity it already holds for a DPoP-bound access token, or present a token that its session runtime has already obtained.
`@legion/envoy-client` and claude-envoy import it; the Go half is `packages/envoy/internal/cipherclient`.
This package has no `AGENTS.md` or `README.md`.

## Parts

- The exchange: presents a subject token, proves a key of its own, and renews the token in hand.

- Identity sources: a pod's projected token, an OIDC token a file holds (a JWT that one of the broker's configured OIDC issuers signs), a Compute Engine machine's metadata token, a workload identity pool, a GitHub Actions run, a person's sign-in, and a device login for a machine with no platform identity.

- The token file: the session runtime alone exchanges and renews the token.
  The client opens the file at each use and proves the session key, so it observes a replacement made with rename and never trades for a missing or expired token.
  It reads the session's mail path, its problem and how often the path was changed from the file where the runtime wrote them there, and a file without them still reads.

- Sign-ins: where a person's sign-in on this machine lives, which person a session acts for, the sign-in client that renews it, which the environment names or else the machine's settings file `~/.config/agent-secrets/config` (`src/settings-file.ts`), read as `agent-secrets` reads it, and when a sign-in this machine cannot renew is passed over for the machine's own identity.

- Proof: the one RFC 9449 signer, which also signs the broker's own session proof.

- Wire names and environment: the names the exchange is spoken in, and the variables a deployment sets, which the Go client reads too, so a deployment writes one set of values.
  The Go client reads the metadata host, `GCE_METADATA_HOST`, from the environment its caller supplies; this client reads it from `process.env`, even when `machineIdentity` gets another environment.
  The Go client requires the spelling `localhost` for a plain HTTP broker at that hostname because alternative spellings such as `LOCALHOST` or `localhost.` can use `HTTP_PROXY`.

It depends on `@legion/contracts`, `jose` and `openid-client`.

## Invariants

- Both halves replay one wire corpus, `packages/envoy/internal/cipherclient/testdata/wire.json`: the whole of what a request carries and what a client may read from an answer.
  So a field one client starts to send or read fails its own suite, and a field added to the corpus fails the other client's until it follows.
  The signer mirrors `packages/envoy/internal/dpopproof`, the wire names `packages/envoy/internal/cipher/oauthwire`, and the pool, person and GitHub Actions sources port the Go client's.

- Both halves read and write the device-login file in one format and take the same lock beside it before a refresh, so one process on a machine refreshes the login at a time, Go or Bun.
  A refresh token the broker replaced still works for five minutes, so a refresh whose answer was lost is sent again inside that window; spent after it, it ends every refresh token of the login.

- Each exchange identity is read when it is traded, not once at start, because the grant issues no refresh token.
  A token-file session takes no part in the exchange or its renewal loop.

- The clients store the device login's private proof key in the login file.
  The Go client also stores a session's private proof key beside its token in the owner-only cache under `$XDG_RUNTIME_DIR`.

- This package reads a person's sign-in records and never writes one; the Go client is their only writer.

- Every OAuth request this package sends to the broker goes through one module (`src/broker-request.ts`), which attaches the DPoP proof a request needs and words a failed request one way.
  The one other request, the pass-over check's `GET /v1/enrollments/self` under a session proof, is `src/signin-pass-over.ts`'s, and its refusal names the check, the status and a code of the broker's form, never the broker's text.

## Decisions

- A machine with no Go binary and no systemd can make a device login with this package alone.

- The metadata source never uses `fetch` or a global agent: those can follow proxy variables, and a proxy would be handed the machine's identity token.

- A sign-in this machine cannot renew (no sign-in client, or another one than the person's) is passed over once it holds no live enrollment, and the machine trades as itself, as the Go `agent-secrets` chain does.
  Any answer of the broker but live or not live stops the trade, so a session never acts as the machine where the person's sign-in may still serve.

- The token client trades again once half a token's life has passed, as the Go client does, and `testdata/renewal.json` holds both to that rule.
  On a machine whose name lookups stall for minutes, half a life leaves the retry loop the other half to renew in, where the renewal at five minutes before the expiry left it five minutes.
  While that token is live, the loop's waits are at most half of what is left of it and at least a second, unless a 503's `Retry-After` asks for longer: after a failed trade, the next lands before the token lapses where that wait and a trade the broker answers both fit in what the token has left (`#retried`).

- The hub refuses a token whose answer names the problem `try_again` for as long as the token lives, since the broker could not tell its session's mail path.
  So both clients trade again 30 seconds after such an answer, and 30 seconds after each trade that fails while such a token is in hand.

- This client keeps the error of its last failed trade until a trade brings a token (`whyNone`), since a host without a path names it to its agent.

- An answer with the problem `another_list` also says in which parts the token's list of projects differs from the one that another connection of its session holds (`envoy_list_differs`).
  The hub admits that same token once the other list is free, so this client renews it at half its life, as any other.
  A connection's keeper trades once more at the hub's second refusal of it, as for any other token too.
  A token file hands on both fields.
  This client takes from `envoy_list_differs` only the words `projects`, `access` and `identity`, since hosts show them to a person and to an agent.

- A client whose host names mail paths also asks for the word `member` in its token's rights (`envoy_member`): `full` for a person who sees every public project, `limited` for one who sees only the projects that name them.
  It has no option of its own, since only the services of the new mail path read the word.
  A host that names no path does not ask for it, because a role service that does not know the word refuses rights that have it.
  The client hands the word on and never acts on it.

- Each trade names the sessions that its session replaces until the hub has admitted a connection of the session.
  This client opens no connection, so its host calls `admitted()`.

- The retry loop's trade sends its form as a stream of the form's bytes, framed by their length, because Bun reads a stream body only once the connection is open and the request's headers are written.
  The stream pulls only when read, so a trade that runs out of time says whether the runtime began reading its body, and names an answer that never came back only where it did.

## Build and deploy

It is private and never published, and has no build of its own: the plugins inline it in their bundles.
`bun run test` runs its suite under the row-deadline preload; Bazel gives it the Go corpora it replays (`BUILD.bazel`).
Bazel runs the device-login and renewal-cycle cases in separate small targets so that their local brokers do not add to the general suite's deadline.

## Where to start

- `src/token-client.ts`: the exchange and its renewal.

- `src/environment.ts`: how a client is built from the deployment's variables.

- `packages/envoy/internal/cipherclient/testdata/wire.json`: the wire both halves keep.

## Component notes

- `.dispatch/architecture/broker-client.md` at the repository root: the broker token client.
