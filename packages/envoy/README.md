# envoy

Docker-first cross-machine notification routing for AI agent sessions.

## Goals

- Route GitHub, Slack, WhatsApp, and agent-to-agent notifications to the correct agent session

- Keep all envoy-owned code and infrastructure in this repo

- Run every envoy component inside Docker containers

- Avoid host installs except Docker on remote machines that need it

- Inject secrets only at runtime via the `secrets` wrapper from `~/.dotfiles/shims/secrets`

## Repo boundaries

This repo owns:

- NATS cluster config and container packaging

- Envoy shared code

- Envoy listener / router / webhook receivers

- Compose files, deploy scripts, and Dockerfiles

This repo does **not** silently absorb changes to other maintained software.

If envoy needs changes in `@sjawhar/whatsapp-mcp` or another maintained repo:

- make that change in the other repo

- keep it as a separate clear jj change/commit

- do **not** bundle it into an existing `sami` octopus merge

- document the dependency here under `docs/external-repos.md`

## Secrets

Secrets are never stored in this repo.
Runtime injection uses:

```bash
secrets ENVOY_SLACK_SIGNING_SECRET ENVOY_GITHUB_WEBHOOK_SECRET -- <command>
```

Current secret names:

- `ENVOY_SLACK_SIGNING_SECRET`

- `ENVOY_GITHUB_WEBHOOK_SECRET`

The secrets broker (`cmd/cipherd`) supports these types for `agent-secrets secret create --type` and `secret retag --type`:

- `github-app`: stores an App id and private key; releases installation tokens for its listed GitHub owners.

- `google-login`: stores an `authorized_user` credential; releases a Google access token, not the refresh token.

- `azure-login`: stores `{"tenant_id":"<tenant>","client_id":"<client>"}`;
  releases JSON with `tenant_id`, `client_id`, `federated_token` and `expires_at` (RFC3339 UTC, from the token's JWT `exp`).
  Set `BROKER_AZURE_LOGIN_SECRET` to the one agent-secret name allowed to release that token; unset, every Azure release is refused.
  It names the stored secret, and a profile of that secret releases the token under its own name too; a profile of another secret never does.
  The configured secret must be human tier in the policy snapshot checked for each release, and its grant decision must record a person's approval, never an automatic grant.
  Retagging another secret to `azure-login`, or retagging the configured secret to agent tier, releases no Azure token.
  Each release reads the broker pod's projected ServiceAccount token from `BROKER_AZURE_TOKEN_FILE`, default `/var/run/secrets/azure/tokens/azure-identity-token`.
  Unreadable, malformed or expired tokens refuse the release; token bytes never enter an error or log.
  Mount the token read-only in the broker container alone, with audience `api://AzureADTokenExchange` and a one-hour lifetime.
  Exactly one Entra identity may trust that ServiceAccount subject, since a released token can sign in to every identity that trusts it.

- `google-service-account`: stores `{"service_account":"<id>@<project>.iam.gserviceaccount.com"}`;
  releases a bare Google access token for that account, minted by impersonating it with the broker's own credential, good for one hour.
  Set `BROKER_SERVICE_ACCOUNT_SECRETS` to whitespace-separated `<SECRET NAME>=<account email>` entries, such as `GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com`;
  it, and not the stored value, chooses the account the broker mints for, and a secret it does not bind releases nothing (`class=binding`).
  Each entry names a stored secret, never a profile:
  a profile of a bound secret mints under its source's binding, whatever its own name.
  `--scopes "cloud-platform bigquery"` names the OAuth scopes the token carries, each the part of a Google scope after `https://www.googleapis.com/auth/`;
  without it the token carries `cloud-platform` alone, and the flag is refused on any other type.
  `--admin true` marks a secret whose grant is an administrator's:
  it is human tier, names its `--requesters`, and takes a `--max-grant` of an hour or less, as a `google-service-account` secret does whether or not it is marked.
  The secret's `--requesters` name its one person owner, and at human tier the registered services that may ask beside them.

Without a type, the broker releases the stored value unchanged.

One decoder reads each type's stored value, `secrets.ParseValue`, which the minters, the broker's policy load and `agent-secrets secret` all call.
`secret create --type`, `secret set` on a typed secret, and `secret retag` that changes the type refuse a value that type’s minter would refuse and write nothing.
A retag whose read of the value the store refuses as access denied writes the tags without the check and says so on standard error.
The broker reads each typed secret’s value once for each new version or type, and refuses a secret whose value the decoder refuses as `value-malformed`.

## Layout

- `internal/contracts/generated.go` — generated Go contract output from `packages/contracts/scripts/gen-go.ts`

- `internal/config` — env parsing

- `internal/webhook` — the GitHub and Slack webhook handlers, and the `ENVOY_WEBHOOKS` read at start-up

- `internal/verify` — GitHub and Slack signature verification

- `cmd/listener` — per-machine listener service, which serves the webhook routes

- `docker/Dockerfile` — the one Envoy image, holding the listener, Dispatch, the broker and `agent-secrets`; `docker/merge-window.Dockerfile` — the merge window's conflict worker, `envoy-merge-window`

- `deploy` — compose files and deploy scripts

- `docs` — architecture, constraints, external repo touchpoints

## Development

Run the Go commands from `packages/envoy`:

```bash
go build ./cmd/dispatch ./cmd/listener
go test -timeout 20m ./...
go test -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet ./...
```

`internal/dispatch/api` alone takes close to `go test`'s ten-minute default deadline, so a
run that includes it passes `-timeout 20m` (`docs/testing.md` at the repository root, "Go's
package deadline").

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too (`infra/README.md`, "Changing the module").

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and
`BROKER_TEST_DATABASE_URL` (the secrets broker). Without them most of those tests skip, and
`go test` still prints `ok`. `scripts/dev-postgres.sh` starts a pgvector Postgres and
prints its URL, and `scripts/database-skips.sh` (`scripts/README.md`) fails a run on any
skip.

Build tags hold the slow and live suites, which `go test ./...` does not build: among them
`natslive` (a NATS image, so it needs Docker), `smoke` (the listener image),
`multiprocess` (Dispatch and the broker), and Dispatch's `twobuild` and `memory`
(`cmd/dispatch/README.md`, "Tests"). The `ci-job-*.yaml` files in `.github/workflows/` at
the repository root show how CI runs each.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in
`pmdoc/gen`: they need `bun` and a `bun install` at the repository root. Without `bun` they
skip, except where `CI` is set, where they fail.

`modelreplay` tests need the pinned Quint and its Rust evaluator from `.github/ci-tools.yaml`; the package is outside `internal/` so that another module's model replays, the daemon's among them, can import it.
The installer requires Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
From the repository root, run `bash .github/actions/install-model-tools/install.sh <tools dir>`.
Add the directory of the printed `QUINT` to `PATH` and export the printed `QUINT_HOME`.
The tests fail if Quint or its evaluator is missing.

`internal/dispatch/api`'s `TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce` runs a `pg_dump` and a `pg_restore` of the server's major version or later, from `PATH` or from `/usr/lib/postgresql/<major>/bin` (`postgresql-client-18` on a Debian host), and fails without them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share
Quint traces across replay packages and fault trees. An entry is keyed by the pinned Quint and
evaluator versions, the contents of both executables, every run option, every `QUINT_` variable
the Quint child inherits, and the repository-relative names and contents of every source the
pinned parser resolves for the main model. A cached call reads both executables the first time it
needs their digests, once in a test binary for a file whose size and modification time stay the
same, so a tool rewritten with both kept is not seen; a run without the cache reads neither. The list of sources
the parser resolves is remembered in the cache directory, with the digest of each file in it,
so a call runs the parser again only once one of those files has changed.
Identical inputs reuse traces even in different checkout roots; a change to any of them
generates new traces. Concurrent producers share a per-key file lock. A caller stops waiting
for that lock when its test's context ends, and 30 seconds before the test binary's deadline
at the latest, where it fails naming the lock it waited for rather than reaching go test's
timeout panic. A run publishes its traces only once it has decoded every one of them, so a
command that fails, that writes output which does not decode, or that is cancelled leaves no
entry. With the variable unset, each call generates its own.

## Merge window conflict worker

`cmd/merge-window` (`internal/dispatch/mergewindow/conflicts`) answers the merge window's
questions for Dispatch: `POST /v1/conflicts` asks whether landing a pull request's head, on top of
the layer below it in a stack, adds a conflict to another pull request's head, by the method of
`.github/scripts/priority-conflicts.sh` at `MethodVersion`; `POST /v1/forward-merges` asks
whether a head's new commits only merge the base in, each one a merge whose other parents the base
holds; `GET /livez` answers while it serves. A request carries at most 64 questions or pairs, and
the Go client sends any number of forward-merge pairs 64 at a time; a repository that is not
`<owner>/<name>` in GitHub's characters, or a commit that is not a full 40-digit SHA, is refused
`400` before any git runs.

An answer is `clean`, `conflict`, `change_conflicts_base` or `error`. `files` holds the first 100
of the files git names, sorted, up to 8 KiB of names, and `file_count` counts them all, so a
response stays within the size the client reads. A stacked head is judged only when the layer
below it is one of its ancestors; otherwise the answer is `error`, naming the stack as not up to
date. The worker keeps up to 200,000 answers in memory, keyed by `MethodVersion` and the commits:
every verdict, and that `error`, which is a fact about the commits. It keeps no other `error`, so
the next request asks git again.

It keeps one bare, blobless clone per repository and fetches, once for a request, only the commits it lacks, each under a ref of its own (`refs/fetched/<fetch time>/<sha>`), so the server sends only what the clone does not hold.
The existence probe cannot fetch: it runs without a promisor remote.
If the batch fetch fails, each question fetches its own commits.
A commit the origin no longer serves then fails only the questions that name it.
The worker merges with `git merge-tree` and checks out no tree.
Every git it runs ignores the system and global configuration and its HOME, so no merge driver, hook or filter that a pull request's tree names can run.
After every 32,768 fetches, comparisons and forward-merge answers it runs a maintenance pass beside the questions: it rolls a clone's small promisor packs into one, choosing them as git's geometric repack does, and keeps the 1,024 fetched refs of the latest fetches, ordered by fetch time, never by a commit's own dates.
The landings and merges it keeps for a base, and the loose objects they name, stay until the first comparison request (`POST /v1/conflicts`) at a base that the recorded one does not descend from (a newer base, the first base, or a base after a force-push), which clears them and moves those loose objects aside for the next pass to delete.
A forward-merge request moves no base, since its answer reads only the base it names.
The method needs git 2.43 or later.

Each request carries the token the fetch uses, and git gets it only through its environment,
lazy blob reads included: no argument, configuration file or answer holds it. The worker has
no authentication of its own, so its deployment admits Dispatch's pods alone.

| Setting | Default |
| --- | --- |
| `MERGE_WINDOW_LISTEN` | `:8780` |
| `MERGE_WINDOW_GIT_DIR` | `/var/lib/merge-window` |
| `MERGE_WINDOW_ORIGIN` | `https://github.com` |
| `MERGE_WINDOW_PARALLEL`, the comparisons that run at once | the container's CPU limit (`GOMAXPROCS`) |

The release publishes it as `ghcr.io/cybermonklabs/legion/envoy-merge-window`, built from
`docker/merge-window.Dockerfile`, which pull requests build too (CI's `merge-window-image` job).
The `envoy-infra:gcp:Dispatch` input `mergeWindowImage` runs it beside Dispatch and sets the
app's `DISPATCH_MERGE_WINDOW_WORKER_URL` (`infra/README.md`). The release's first push creates
the GHCR package `envoy-merge-window` private, and the component's pods pull with no credential,
so an organization owner sets that package public after that first push.

## The edge listener

`ENVOY_EDGE_UPSTREAM_URL` makes a listener the edge listener, the one an outside person's agents reach Envoy through with the agent token the person made in Dispatch and the edge's address alone (`docs/site/src/content/docs/dispatch/for-agents.md`, "An agent outside the deployment").
The edge is a front (`cmd/listener/edge.go`): it holds no store, no bucket, no stream read, no session consumer, no role lane and no NATS connection of its own, and no setting of it names a project.
It admits each request by asking Dispatch about its agent token, forwards each session route to the shared listener at `ENVOY_EDGE_UPSTREAM_URL`, and serves the relay socket (**The relay socket**, below).
That shared listener asks Dispatch about the token again and holds the session to the projects Dispatch answers the token sees now (**A shared listener's side of the edge**, below), so neither listener takes the other's word about a token.
`ENVOY_EDGE_PROJECTS` is retired: a listener that sets it refuses to start, edge or not, naming the variable, since the edge reads each token's projects from Dispatch at every request.
`deploy/README.md` lists the edge's settings and the ones it refuses to start beside.

- **Start**: the edge needs `ENVOY_EDGE_UPSTREAM_TOKEN_FILE`, `ENVOY_AGENT_TOKEN_DISPATCH_URL`, `NATS_URLS`, and `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`.
  It refuses to start beside any setting that admits a caller by something other than an agent token, holds a project list, reaches the secrets broker, connects to NATS by a stored seed or through a proxy, or serves a webhook (`validateEdgeMode`, `resolveEdgeSettings`).
  It refuses a `NATS_URLS` URL that carries a user name or a password, since nats.go would present that user in place of each session connection's edge-session credential, and one of another machine unless `ENVOY_ALLOW_REMOTE_NATS=1`, by the rule every listener's bus client keeps (`bus.RefuseRemoteNATS`).
  Each refusal names the variable.

- **The gate**: every request but `GET /healthz`, `GET /readyz` and `GET /livez` first spends one request of its caller's address bucket, a burst of 20 and then five a second for each address and process (`edgeAddressLimit`, `ciphertoken.DefaultAddressLimit`); an address with none left is refused `429` with `Retry-After`, and Dispatch is asked nothing.
  Then it spends one request of its bearer's own bucket, a burst of 64 and then two a second for each agent token and process, kept under the token's SHA-256 (`edgeTokenLimit`): what 16 sessions of one person send on one token, each with its heartbeat and its relay socket, and their sends.
  A token with none left is refused `429` with `Retry-After` and the reason `agent_token_rate_limited`, and Dispatch is asked nothing.
  A replica keeps at most 10,000 such buckets, each dropped once it is full again or once Dispatch refuses its token; past that, a token with no bucket is refused `503` with `Retry-After` and the reason `agent_tokens_at_bound`, logged (`edgeTokenBucketsKept`).
  Both bodies are `listenerwire.EdgeRefusal`.
  Then its bearer must be an agent token that Dispatch accepts at that moment, asked at every request with no answer kept (`agenttoken.Admit`): a person's token, not revoked and not read-only, whose answer names at least one project.
  A request with no bearer, or with any other bearer (a revoked or read-only token, one whose person sees no project, a broker token, the shared listener token, an identity token), is refused `401` with the body every unknown credential gets, `{"error":"unauthorized"}`.
  A request whose token Dispatch gives no answer about is refused `503` with the `Retry-After` Dispatch named, or 1, and the code `agent_token_unanswered`.
  Nothing of a refused request is forwarded, and each refusal logs one line naming the path and the class, never the token.
  An admitted request gives its request back to the address bucket, and so does one its token's bucket refused, so the address bucket bounds the asks about bearers Dispatch admits nothing on, and the token's bucket the requests of a token it admits (`edgeGate`).

- **Behind Google's load balancer**: the edge is reached through Google's global external Application Load Balancer, so every request comes from one of its proxies, in `35.191.0.0/16` or `130.211.0.0/22`, or `2600:2d00:1:1::/64` over IPv6 (Google's "GFE proxy ranges").
  That holds for container-native backends (zonal NEGs), which the edge's route uses: behind instance-group backends kube-proxy rewrites the source to a node's address, and every request would be keyed on the node.
  From those ranges the gate reads its caller's address from the second-to-last entry of the one `X-Forwarded-For` line the balancer writes, and keys the address bucket on it; an IPv6 caller is keyed by its `/64`.
  A request from those ranges with no `X-Forwarded-For`, more than one line, a line of one entry, or an entry there that is no IP address gets `400` before Dispatch is asked anything, logged as `edge: request without the address Google's load balancer forwards`.
  A request from any other address is keyed on its connection, and its `X-Forwarded-For` chooses nothing (`edgeCallerAddress`, `cmd/listener/edge_forwarded.go`).
  The `400` body is the listener's plain error (`listenerwire.APIError`).
  That trust rests on the deployment, not on the code: only Google's Application Load Balancer may front the edge port. Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.
  Keying an IPv6 caller by its `/64` hands one host that holds a `/48` 65,536 buckets (read from the code, not measured); a `/56` or `/48` key, or one ceiling shared by every bucket, would bound that.

- **The forward**: the edge forwards only the shared listener's `/v1` session routes that the clients call (`packages/envoy-client/src/transport.ts`) and its own check of a session: `POST /v1/interests/subscribe`, `POST /v1/interests/unsubscribe`, `GET /v1/interests/{session}`, `POST /v1/messages/send`, `POST /v1/messages/publish`, `POST /v1/roles/set`, `GET /v1/roles/{role}`, `GET /v1/sessions`, `DELETE /v1/sessions/{session}` and `POST /v1/sessions/{session}/edge-check` (`edgeForwardedPatterns`).
  Each goes to `ENVOY_EDGE_UPSTREAM_URL` with the edge's projected platform token as its bearer, read from `ENVOY_EDGE_UPSTREAM_TOKEN_FILE` at each forward, and the caller's agent token in the header `Envoy-Agent-Token` (`listenerwire.AgentTokenHeader`).
  The caller's own `Authorization`, any DPoP proof, its cookies and any `Envoy-Agent-Token` it wrote itself are dropped (`edgeHopHeaders`).
  The client gets the shared listener's answer as it is; a hop token that cannot be read, a redirect, which the edge never follows, and a shared listener that does not answer within 9 seconds of the request reaching the gate, less whatever the gate's ask of Dispatch took, are `503` with `Retry-After: 1` (`edgeAnswerMargin`).
  That leaves a second of the edge server's 10-second write deadline (`edgeServerWait`) to write the `503`, and the client's own attempt ends after 5 seconds, so a longer wait would hold the connection for an answer that reaches nobody.
  An open relay socket is not held to those deadlines: the upgrade clears them, and the socket bounds each of its own writes.
  Every other path is `404` at the edge, each of the broker's among them (`/v1/oauth/token`, `/v1/oauth/device_authorization`, `/v1/project-repositories`, `/v1/secrets/…`): the edge holds no broker client and no broker URL.
  `/metrics` is not served on the edge's port.

- **Health**: `GET /healthz` and `GET /readyz` answer `200 {"status":"serving","mode":"edge"}` whenever the process serves, and `GET /livez` answers `204`, each with no credential (`edgeServing`).
  The edge waits on nothing of its own: a replica that cannot reach Dispatch, the shared listener or the hub answers each request with that one's refusal, as every other replica would.

- **Stop**: at `SIGTERM` or `SIGINT` the edge closes every relay socket `1012 listener_stopping`, so its client opens it again on another replica at once, stops serving within its grace, and closes every session connection (`runEdge`).

### A shared listener's side of the edge

A shared listener admits a Dispatch agent token only on a request that an edge forwards and proves with its own platform credential, which is no stored seed and no shared token (`cmd/listener/edge_hop.go`).
Its four settings, `ENVOY_EDGE_HOP_OIDC_ISSUER`, `ENVOY_EDGE_HOP_OIDC_AUDIENCE`, `ENVOY_EDGE_ACCOUNTS` and `ENVOY_AGENT_TOKEN_DISPATCH_URL`, are set all four or none.
A listener without them admits no edge-forwarded request, and every other caller of a listener keeps the admission it has.

- **Admission**: a request that carries `Envoy-Agent-Token` is admitted only when its bearer is a platform identity token that the hop's own verifier, apart from the listener's `ENVOY_OIDC_*` pair, verifies for an account `ENVOY_EDGE_ACCOUNTS` lists, and only for an agent token that the Dispatch at `ENVOY_AGENT_TOKEN_DISPATCH_URL` accepts at that moment, asked at every request (`admitForwarded`).
  Every other such request (the header beside no bearer, the shared token, a broker token or a token of an unlisted account, or a token Dispatch refused) gets the `401` and the body every unknown credential gets, which name no session and no project.
  A hop whose issuer cannot be read yet is `503` with `Retry-After: 1`, and a token Dispatch gives no answer about is `503` with the code `agent_token_unanswered`.
  A listed account's token with no `Envoy-Agent-Token` is `403`: an edge account only forwards (`edgeAccountOnly`).
  Only a bearer of the hop's issuer, naming its audience and, as its subject, an account `ENVOY_EDGE_ACCOUNTS` lists, each read before anything is verified, is asked of the hop's verifier, so a token of the listener's own `ENVOY_OIDC_*` pair is verified once, by its own branch, even where the hop shares that pair.
  Each request admitted this way is counted as `credential="agent_token"` in `envoy_listener_requests_total`.

- **The hold**: the request is held as a limited member's is (**A held request**, below), to the projects Dispatch answered for the token, each in the form the listener's view of `envoy_private_projects` gives it, as for every session.
  It has two rules of its own: no GitHub topic is followed, each refused `403` with the reason `github_not_served`, and the binding (`cmd/listener/edge_bound.go`).

- **The binding**: an agent token names a person, not a session, so the session's record in `envoy_sessions` is the one place that says which token's session it is (`session.SessionEntry.Edge`, stored under the keys `edge_token`, `edge_owner` and `edge_checked_at`).
  A record that names a person or an answer's time beside no token is read as no record.
  The first edge-forwarded registration of an id creates that record, bound to its token, before it changes anything else of the session (a KV create, `session.SessionRegistry.BindEdgeWithin`), and is refused where the id's known-session record names another principal.
  A second registration of the id with the same token while that first one is still in flight is refused `503` with the reason `first_registration_in_flight` and `Retry-After: 1`, with nothing changed.
  Every later edge-forwarded request acts only on a session whose record names its token, and any other is refused `403` with the reason `session_not_bound`, so no outside token acts as an in-house session or as another token's session; a read of a session's interests (`GET /v1/interests/{session}`) is held to the same rule.
  The bound token's own writes keep the binding; any other credential's registration, heartbeat or role claim ends it, and the session returns to its plain relay subject.
  A registration and a role claim read the binding again at the bucket's leader before each change another credential's session could suffer (the known-session principal's admission, the release of refused role claims, the replica's admission of the token, each consumer filter and interest row), and are refused `403 session_not_bound` with nothing further changed once the record no longer names the token (`reconfirmEdgeBinding`).
  A delete removes the record only at a revision bound to the token (`session.DeleteConditions.EdgeToken`).
  An edge-bound session's frames go on `notifications.envoy.deliver.<token id>.<session id>` (`bus.EdgeDeliverSubject`), with receipts on a reply subject that names the token's id and the session (`bus.EdgeSessionReplySubject`), each spelled from the record alone.
  The NATS auth service grants an edge connection only the subjects spelled with the token that connection presents (`natsgrant.EdgeSession`), so the hub holds the binding too.
  `POST /v1/sessions/{session}/edge-check`, served only on an edge-forwarded request, answers by its status alone, with no body: `200` for a session bound to the request's token, `200` with nothing written for an id with no record, since a client opens its socket before it registers, and `403 session_not_bound` for every other (`edgeCheckHandler`).

- **The recheck**: every edge-forwarded request on a bound session, and each edge check, writes Dispatch's answer on the record when its projects changed or the record's answer is 15 seconds old (`recheckEdgeRecord`), and writes nothing over the record a first registration still holds the binding with.
  Every write of the token's own writes the projects of its answer only where that answer was asked after the one the record holds, so a request whose ask began before Dispatch took a project off the token puts no project back.
  A token Dispatch refuses writes and deletes nothing, since its refusal names no token id the record could be compared with.
  The relay sends the session a frame only while the record's answer is younger than 40 seconds (`agenttoken.AnswerLife`), and holds every frame, unacknowledged, while it is not, so a revoked token, or a token whose Dispatch stops answering, is sent nothing more and loses nothing.
  It withholds a frame of a project the answer no longer names, and drops that project's topics from the session's interests and from its consumer's filter (`sessionRelays.edgeBoundVerdict`, `dropUnservedEdgeTopics`).
  The edge's socket asks Dispatch and forwards the session's edge check every 20 seconds, so a change in Dispatch stops a project's delivery within 60 seconds.

- **The bound**: one person holds at most 16 live edge-bound sessions, and a first registration past that is refused `429` with the reason `edge_sessions_at_bound` and `Retry-After: 60` (`edgeSessionsPerPerson`).
  It holds for first registrations sent at once, on every shared listener replica, because each one creates its record first and counts the person's records that precede its own in the bucket's order (`session.SessionRegistry.EdgeSessionsAheadOf`).

### A held request

A held request is a limited member's on a broker token (`withLimitedHold`) or one an edge forwarded with an agent token (`withAgentHold`), and the projects of its hold are the ones it is held to.
The header of `cmd/listener/project_scope.go` lists the rules and the function that holds each:

- **Topics**: a registration follows only the session's own agent subject, the topics of the hold's projects, a GitHub topic for a limited member's session and none for an agent token's, and a Slack topic of one exact channel that a project of the hold names in the view of `envoy_private_projects` (`edgeTopicHold`, `limitedTopicRule`).
  The `403` of a refused registration lists each refused topic, with the reason `github_not_served` when each is a GitHub topic of an agent token's session, in its public form or a private project's (`edgeGitHubTopic`), and `topic_not_in_project` otherwise, and nothing of the registration is stored.
  The topics the session's interest record already holds, which another listener may have stored under another credential, are held to the same rule at each registration, a registration planned again after a conflict included.
  Each one the rule refuses is removed from the record and from the session's consumer, and the answer's `warnings` name it.

- **Publishes**: `POST /v1/messages/publish` takes only a role subject in the form that names the project, `notifications.role.<KEY>.<role>`, of one of the hold's projects and for a role that works for that project;
  anything else gets `403 topic_not_published` (`edgePublishRefusal`).

- **Senders**: `POST /v1/messages/send` and `POST /v1/messages/publish` take only a message from the session itself: `source` `agent` or left out, and `source_session` the session the broker token names, or a session the agent token registered.
  Any other gets `403 sender_not_session` (`edgeSenderRefusal`), so no held session sends a message under another source, such as a Dispatch event or a person's message, or under no session.

- **Roles**: `POST /v1/roles/set` and `GET /v1/roles/{role}` take only a role that works for one of the hold's projects, else `403 role_not_in_project` (`edgeRoleRefusal`).
  A role held by a session whose registering token listed none of the hold's projects, live or lapsed, reads as one no claim holds (`edgeScope.holderConfirmed`): `GET /v1/roles/{role}` answers it `404 unclaimed`, and a publish to it and a claim's `409` name no holder, client instance, state, last registration, hand-back or claim revision (`edgeScope.namesHolderConfirmed`, `roleHeldElsewhere`). The holder is another project's session, whose id and activity the hold shows no one; a publish still reaches it.
  A lapsed holder whose session record is gone has no projects to show, so it reads as unclaimed even to a reader of its own project: the rule fails closed, and a soft claim still takes the role from a holder that stopped answering.
  A read of a holder's session that does not answer is the `503` with `Retry-After: 1` every listener gives it, in the listener's own words, which name no holder, and the read's error goes to the log (`edgeScope.unresolved`): a role read's and a role send's resolution of the holder, and a soft claim's read of the holder's liveness or of the predecessor it names.
  So is a leader read that confirms a session's stored record and does not answer (`edgeScope.confirmUnanswered`), wherever the hold reads one: the role read's holder, either `409`'s holder, a row of the session list, a Legion agent's session or its replacement, and the session a send, the full view or the registration view names. That `503`'s body names no session, since the read's own error names the session it read, which the read did not confirm and the request may not have named; the read's error goes to the log with that session.
  A role send whose forward the bus refuses, or whose window ends after its last forward met an earlier forward still in process (the `503` with `maybe_stored`), is answered for a holder the hold does not show in the listener's own words under the same status and code, since the forward's error can name the holder's agent subject (`roleSend.shownForwardError`). So is a repeat whose stored forward cannot be read back (the `503` with `Retry-After: 1`), whose read's error names the subject it read, also where that is the forward to the role's earlier holder that a sender's repeat after it took the role answers (`roleSend.deliveredHeld`).
  Each registration first releases the claims of another project's roles that the session holds, which another listener granted it or a credential that saw more did, and the answer's `warnings` name them (`store.Registry.ReleaseRefusedRoleClaims`).
  It finds them in the session's stored interest row and in the listener's view of the role claims, which it may serve up to 2 minutes after it stopped following the role bucket, so a claim the view does not show yet is released at a later registration; while the view cannot be served, the release reads the role bucket itself.
  Each release frees the claim it read: a claim granted to the session again after that read stands, and the next registration's release frees it.
  A release that fails refuses the registration with the retryable `503`, and nothing of it is stored; the `503` names the claim record the bus answered and the release could not read or free, or says the bus did not answer. It renews only the session's claims of roles of the hold's projects.
  A claimant made live again is handed the kept messages of the hold's projects' roles alone.

- **Sends**: `POST /v1/messages/send` reaches only a session whose registering token listed one of the hold's projects, confirmed by its newest record on the session bucket's stream, read from the stream's leader with its headers (`edgeScope.showsConfirmed`): a record the server wrote, such as a RePublish of another stream at the session's key, reads as absent.
  Any other target, and one the session registry reads as gone, gets the `404` of a session no listener has heard of, and no wake is reported (`edgeScope.hidesConfirmed`); a confirmation read that did not answer is the bus-unavailable `503`.

- **Reads**: `GET /v1/sessions`, `GET /v1/registry/{session_id}` and the three `/v1/legion/agents` reads answer only the sessions and Legion agents of the hold's projects, each session with only those projects' roles and topics (`edgeScope`);
  any other session gets the `404` of an unknown one.
  Each session shown is confirmed by its stored record as a send's target is.
  A Legion agent is shown only when its session is a session of its issue's project, a record bound to its key, so a gone agent of the hold's own project is not shown either; its replacement is shown only when that is such a session too (`edgeScope.showsAgentConfirmed`).
  `GET /v1/sessions/{session_id}/successors` names only the successors the hold's projects show, each confirmed by its stored record as a send's target is (`shownSuccessors`).
  A session's own `GET /v1/interests/{session_id}` shows the topics of the hold's projects alone.
  `GET /v1/interests/` and another session's `GET /v1/interests/{session_id}` get `403 session_not_in_project`, and a write of the Legion agent registry gets `403 legion_registry_not_written`.

- **Frames**: the relay hands a held session a frame only of a project of its hold, as the session's own message, or as a GitHub event of a limited member's session; an agent token's session is handed no GitHub frame (`limitedFrameVerdict`, `agentFrameVerdict`, `cmd/listener/edge_frames.go`).
  A limited member's session is held to the token its replica admitted the session's registration or role claim on, which the replica keeps in memory (`sessionAdmissions`), and an edge-bound session to its record's answer, which only the bound token's own requests write (**The recheck** above); neither reads another stored record, so no interest row, role claim or consumer filter widens what reaches the session.
  A message on the session's own agent subject that carries a role - a role-lane forward, whose topic names the lane, or a role-marked send, whose role mark names the role - passes only for the project its role's claim works for, judged by the role and not by the subject it is stored on, so a forged role claim cannot deliver another project's role message and a kept or taken copy of the session's own project's role still reaches it; the role is read as the session relay reads it (`readRoleFrame`), by the exact `topic` key, as the plugins read it, and the exact `role` key, so a field `encoding/json` refuses does not hide it.
  A role mark counts only where a role message's topic is (`roleFrameVerdict`, `roleMarkOnAgentSubject`): on a role lane, or on an agent subject in the old form or in the new form under one of the hold's projects; the rule checks the topic's form alone, since it cannot tell which session held a role before. A role-marked frame whose topic is another project's event, a GitHub event, another project's or the wildcard project's agent subject, or no topic is judged by its topic as a frame with no role mark, since the plugin shows it by that topic; on the session's own agent subject a role mark of a project the hold does not name is withheld on any topic, a lane forward of the hold's project's lane among them.
  Any other message there, one whose role that read cannot tell among them, is judged by the topic its envelope names, a send or a dead letter to the session passing.
  The rule reads each field of a frame it judges by - the topic, the role mark, the `source`, and a Dispatch payload's `event`, `delivery`, `project` and `issue_key` - by its exact key, past one leading byte order mark and at any depth, as the session's plugin reads the frame (`exactFrameField`, `exactFramePayload`, through `topLevelJSONFields`, the one reader of a frame's top-level fields, which the relay's `readRoleFrame` reads through too), and withholds a frame that names such a field under more than one key or under a key that differs from the field's name only in case (`"Topic"`, `"TOPIC"`), on which readers disagree, a role message among them. It also withholds a frame with a top-level `"__proto__"` key, however escaped: the plugin's envelope read copies that key onto the envelope as its prototype and reads the fields the frame lacks through it. A frame on an agent subject that `encoding/json` does not read (`json.Valid`) and that is no role message whose topic is a role lane or an agent subject is withheld; on any other subject such a frame is judged by the topic the rule reads, or by its subject when it names none.
  A Dispatch frame (an envelope whose `source` is `dispatch`) is withheld on every branch unless its payload is an event the session's plugin shows, of a project of the hold (`dispatchFrameWithheld`, `dispatchEventProject`): Dispatch sends an issue's event to a session by the session's name - an owner route, a claim, a primary document's or an author's route, a follow, the previous claimant, a mention, a targeted message, a role forward - on the session's own agent subject or the role's lane, under a topic that names no project. The plugin's `renderInbound` reads every Dispatch payload with one function, `readDispatchPayload` (`packages/contracts`), and the rule judges a payload only when it has the shape that function reads an event by (`contracts.DispatchPayloadIsEvent`, over the JSON Schema `bun run gen:go` renders from the same zod schemas, `schemas/dispatch-frame.schema.json`); a targeted frame must hold `event` and `delivery` and nothing else, so no field beside the event the plugin shows decides the frame, and the plugin shows nothing of a Dispatch payload it reads no event of. The project is the event's `project`, or, where Dispatch leaves that empty (a mention's and a targeted message's event), the project its `issue_key` names; both named must agree. A person's message to the session in its own conversation, which names no project, passes on the session's own agent subject when it is that and nothing else (`dispatchDirectMessage`: a `message.created` event of no issue, document or project, whose message is aimed at this session, in this session's thread, with a delivery line of an attempt and a mode alone). Any other frame the rule cannot place in one project - no payload, a payload the plugin reads as no event, an event naming neither, two that disagree - is withheld as `dispatch_project_unread` and logged with its subject, never its content; a comment mention's event names its project on every send, the first and every re-send. A session that is not held is handed every Dispatch frame as before.
  Every frame withheld this way is acknowledged undelivered and logged under its reason: `project_not_held`, `ambiguous_key` for a repeated or case-variant key, `prototype_key` for a `"__proto__"` key, `dispatch_project_unread` for a Dispatch frame the rule cannot place in a project, and `github_not_served` for an edge-bound session's GitHub frame.
  A relay replica that admitted no registration or role claim of a limited member's session since it started relays it nothing until the session registers or claims a role through it again, at its next heartbeat, and its messages wait in its consumer.
  A role claim through a replica renews the session's record there and so moves the session's relay to that replica, which admits the session on the claim's own token as a registration does, so its messages keep reaching it.
  A replica forgets a session's admission once the session's record has left its cache and the admission is older than one prune pass (30 s), so it keeps no list for a session that deregistered or lapsed.

Every refusal of a project rule above has the body `listenerwire.EdgeRefusal`, whose comment in `listenerwire/listenerwire.go` names each reason and says how a client reads a refused registration's `refused` list.

Every listener that checks broker tokens records the registering token's projects on the session's entry in `envoy_sessions` (`session.SessionEntry.Projects`), and an edge-bound session's entry holds the projects of the token's latest answer.
A held request's send and read rules read that record, and no answer of the API carries it.

A session record and an interest row each name the key they are stored under (`session_id`), which every writer sets.
The server itself stores a record when a request names a key's subject as its reply subject, so a record that names another key, or names its key with no `machine_id`, no positive `updated_at` or (a session record) no `projects`, is no registration and reads as absent on every listener (`session.DecodeEntry`, the store's `boundInterest`).
The next write of such a record replaces it at the stream sequence it is really stored at.
A session record that names no key was written by an earlier build: every listener reads it as before for its sweeps, reapers and role routes, and a held request reads it as no project's (`edgeScope.shows`), so the hold lists such a session to no one and answers a send to it as to a missing session until the session's own listener writes the key.
A role claim that renews such a record writes the projects of the claim's own token, as a registration does, and never the record's: written back under its key, the record's projects would read as the session's own registration of them.

On every listener, a role claim's key is `store.RoleClaimKeyOf` of the name it was claimed under, and that function's comment says which key each name gets.
A free-form role under a project (`PRIV.lead-reviewer`) is that project's own claim, keyed `<project>.<role>`, beside the claim of the same name under no project;
every other name keeps its bare role name as its key.
`POST /v1/roles/set` refuses with `400`, naming both projects, a Legion role under any project but the one its own name gives, and the hold's role and publish rules read a role's project by that function too.
A role message on a lane in the form that names a project, for a Legion role of another project (`notifications.role.PRIV.legion-infra-reviewer`), reaches no holder: the role lane drops it with the delivery exception `no_holder` on the lane's exception twin, as for any role message that reaches no holder, and `POST /v1/messages/publish` refuses it with `400` naming the role's own project (`roleLaneProjectError`).

## The relay socket

`GET /v1/sessions/{session}/relay` is a WebSocket that only the edge listener serves (`cmd/listener/relay_socket.go`).
A session that holds no NATS connection of its own, an outside person's agent, receives its relay frames on it and answers them over HTTPS, for as long as Dispatch accepts its agent token and the shared listener holds the session bound to that token.
Every other listener answers the path `404`, an upgrade included (`relaySocketNotServed`).

- **The upgrade**: the gate admits the agent token first, as on every route (`Authorization: Bearer <token>`); then a `{session}` that is not one NATS subject token (it holds a `.`, `*`, `>`, white space or a control character) gets `400`, since its relay subject would be a wildcard or reach under another session's, and so does an upgrade without the subprotocol `envoy-relay.v1`.
  The edge then forwards the session's edge check: an upgrade the shared listener refuses gets that answer as the shared listener wrote it, `403 session_not_bound` for a session another token or an in-house credential registered, and a check that gets no answer within the gate's 9 seconds (**The forward**, above), or gets a redirect, is `503` with `Retry-After: 1`.
  An id with no record is served, since a client opens its socket before it registers, and the registration's create alone binds the id.
  A fifth socket of one pair of a token and a session on one replica (`relaySocketMaxPerPair`), or a person's seventeenth on one replica, over all of their sessions and tokens (`relaySocketMaxPerCaller`), gets `429` with `Retry-After: 5`; an upgrade past the replica's 256 sockets, or while the listener stops, gets `503`, on which the client opens it on another replica.
  An `Origin` of another host gets `403` (a client outside a browser sends none).

- **The connection**: the socket takes the NATS connection of its pair of token and session (`edgeSessionConns`, `cmd/listener/relay_socket_conn.go`): one for each pair that holds a socket on the replica, which that pair's sockets share and which closes with its last socket, and which a socket another token opened for the same session id never shares, so a stranger's token cannot hold the connection a session needs.
  The NATS auth service admits it with the edge's platform token (`NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`) and the agent token (`natscred.EdgeSession`), lists it as `edge-session/<machine id>/<session id>`, and grants it the session's relay subject spelled with the token's id and the publish of that session's own receipts, and nothing else (`natsgrant.EdgeSession`); a connection that does not open, or has not opened within the gate's 9 seconds (**The forward**, above) whatever each of the hub's servers takes to answer, is `503` with `Retry-After: 1`, and a connection every socket of its pair gave up on is closed once it opens.
  The hub ends the connection's user at most 30 seconds after the auth service's decision, and the connection reconnects with the same credential, so the auth service asks Dispatch again; a frame published while it reconnects gets no receipt, and the shared listener's relay sends it again.

- **Frames**: text frames of JSON. The listener sends a frame of more than 4 KiB as one text message in fragments of 4 KiB (`relaySocketWriteFragment`), which a WebSocket client joins again.
  `{"op":"sub","sid":<int>,"subject":<s>}` subscribes the session's relay subject, which the client names as it knows it (`bus.DeliverSubject`) and the socket subscribes spelled with its token (`bus.EdgeDeliverSubject`); any other subject gets `{"op":"err","sid":<int>,"code":"subject_not_granted"}`, and a second `sub` gets `subscription_limit`, since a socket has one subject to subscribe.
  `{"op":"unsub","sid":<int>}` ends a subscription.
  `{"op":"pub","subject":<s>,"data":<base64>}` publishes a receipt, whose subject must be the `reply` of a frame the socket forwarded in the last 10 minutes and whose data one of the relay's reply words (`received`, `progress`, `done`, `nak`), else `publish_not_granted`.
  The server's `{"op":"msg","sid":…,"subject":…,"reply":…,"headers":{…},"data":<base64>}` is one relay frame, under the subject the client subscribed; `headers` is always present, each name to every one of its values in order.
  A frame the socket cannot read gets `{"op":"err","code":"bad_frame"}` and a close `1008`; a frame over 1 MiB closes the socket `1009`, and a binary frame `1003 text_frames_only`.

- **Order**: the socket handles each frame whole, a `sub`'s subscribe and the flush that makes the server hold it included, before it reads the next one.
  The client's `flush()` is a WebSocket ping, so its pong comes only after every frame sent before it is handled.

- **What it carries**: a frame's receipt subject is the shared listener's, a reply subject that names the socket's token and session (`bus.EdgeSessionReplySubject`), and the socket forwards a frame only with such a receipt (`edgeReceiptOf`), so a client is handed no other session's receipt to publish.
  The connection probe is never forwarded or answered.
  The shared listener has held each frame to the projects Dispatch answers the token sees before it publishes it (**A shared listener's side of the edge**), so the socket judges no frame's project.

- **While it is open**: every 20 seconds the socket pings its client, asks Dispatch about its token again and, on an accepted answer, forwards the session's edge check, and it asks once more when the last answer that held it open reaches 40 seconds (`agenttoken.AnswerLife`).
  It closes `4403 credential_refused` when Dispatch no longer accepts the token (revoked, no project left, its person's access lost to every project) or names another token's id for it, forwarding nothing, so a refused token ends nothing of any session, and also when the shared listener refuses the token `401`.
  It closes `4403 session_not_bound` when the shared listener refuses the edge check `403`: another token or an in-house credential registered the id, or ended the binding.
  While Dispatch gives no answer, or the edge check gets none or any other answer, the socket stays open until the last answer that held it is 40 seconds old, and then closes `1013 dispatch_unavailable` or `1013 upstream_unavailable`, so its client comes back rather than drop a token that may be live.
  It closes `1013 nats_unavailable` when its subscription is lost, and `1013 slow_consumer` when its client reads its frames slower than they come: past 32 frames or 16 MiB and 64 KiB that the socket holds for it, past 64 MiB that one person's sockets on the replica hold together (`relaySocketCallerPendingBytes`, a quarter of the replica's budget), or past 256 MiB that all of the replica's sockets hold together, whoever opened them (`relaySocketReplicaPendingBytes`).
  The shared listener's relay holds at most 16 of an edge-bound session's frames in flight, awaiting `done` or `nak` (its consumer's MaxAckPending, `relayEdgeInFlight`), and the socket holds 16 of the largest frame the relay sends (1 MiB of headers and data, and 4 KiB of subject and reply), so a client that reads its frames as they come is never sent more at once than its socket holds, however large the backlog and its frames.
  Each socket holds its frames in a queue of its own, which one writer drains in order, so the replica's count of what its sockets' queues hold is exact, a frame blocked on a client that reads nothing included; a frame still in the NATS client's own buffer ahead of a queue is not in the count.
  The listener's stop closes every socket `1012 listener_stopping`.
  The client opens a socket again after 1 second on a `4403`, doubling to 60 seconds, after 5 seconds on a `1013`, doubling to 60 seconds, and at once on a `1012`.
  A close takes at most one second (`relaySocketCloseGrace`), also for a client that reads nothing: a close or a ping waits for the 4 KiB fragment being written, not for the whole data frame, so it can reach a client that reads slowly in the middle of a frame; a close frame the socket cannot write within the second, as for a client that reads too little of that fragment, is not sent, and the connection is dropped; and a write that fails drops the connection at once.
  A frame unanswered at a close, or held by a socket that closed `slow_consumer`, is sent again by the shared listener's relay, which hears no receipt for it, and the socket opened again holds nothing until the relay sends it at most those 16 frames from the session's ack floor, so a reopen loses nothing and never closes again on the same frames.
  So is a frame the NATS client drops past its own pending limits ahead of the queue: the socket stays open, and the frame comes again after the relay's ack wait.

- **Tests**: the `natslive` tests `TestEdgeAgentToken…`, `TestEdgeSessionBound…`, `TestEdgeCurrentProjects…` and `TestEdgeNoProjectList…` of `cmd/listener` run the socket at an edge in front of a shared listener, on the in-process hub and NATS auth service (`internal/testnats`, `testnatscallout`) and a stand-in Dispatch.

## Local end-to-end

Run the reusable local acceptance driver from the repository root:

```bash
packages/envoy/scripts/e2e-local.sh
```

It builds `cmd/listener` and a throwaway NATS server of its own (`internal/testnats/cmd/natsd`), so it needs no container runtime, starts both, and submits signed public GitHub fixtures plus a three-paragraph direct agent message to a stand-in session that takes every delivery from its own NATS consumer.
The driver asserts the one-warning response for a never-seen GitHub repository, refuses a registration naming a port, keeps an unheld role's publish and hands it to the stand-in session that claims that role, keeps a publish to a role whose holder is gone and hands it to that session when it claims the role again, refuses a `keep: false` publish to an unheld role, validates settled pull-request checks, lifecycle and comment topics, PR-less workflow and Actions-job behavior, obsolete-topic absence, and the direct-message summary/body contract `renderInbound` prints.

The NATS server is a process of this checkout's own build, stopped on exit with the listener and the two fake clients.

Evidence remains in `packages/envoy/out/e2e/` after the run:

- `envelopes.jsonl` captures the raw NATS frames.

- `session-frames.jsonl` captures the envelopes the session's own consumer delivered to it.

- `rendered-ts.txt` is every frame rendered by `@legion/envoy-client`'s `renderInbound`, the one inbound renderer.

The OS chooses the NATS and listener ports, and the run builds each URL from the port its own process reports.
`E2E_NATS_PORT` or `E2E_PORT` sets a port explicitly: it is used as given, and one already in use fails the run with `address already in use`.
The session opens no port of its own.
CI runs the driver as the `envoy-e2e-local` job of `.github/workflows/ci.yaml`.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
`CHANGELOG.md` is the history before that and stops where the fragments begin.
