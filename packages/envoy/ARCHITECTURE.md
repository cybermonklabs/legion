# Envoy architecture

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`AGENTS.md` says how to work in it, and `docs/architecture.md` describes the transport, the listener's API and each session's state.

## Principles

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.
  Envoy carries events and messages between agent sessions through the listener's delivery and role routing.

- Deliver to a session only through its own durable consumer on `ENVOY_NOTIFICATIONS`: add no plain NATS subscription and no fallback path.
  The session reads its inbox and followed topics through that consumer, regardless of the sender.
  JetStream delivery is at-least-once, and events can arrive out of order across topics.

- A role claim belongs to a session, not its process.
  The listener forwards a role message only to the role's current holder, never to role-topic subscribers, and drops an echo whose source session is that holder (`cmd/listener/api.go`, `cmd/listener/confirmed.go`).

## Components

- `cmd/listener` with `internal/{webhook,bus,store,session,kvwatch,routing}`:
  the per-machine listener, its webhooks, its `/v1` API and each session's delivery; `deploy/README.md` has its settings and operations.

- `cmd/dispatch` with `internal/dispatch`: the Dispatch server, on Postgres with pgvector; `cmd/dispatch/README.md` and `cmd/dispatch/AGENTS.md` describe it.

- `cmd/cipherd` and `internal/cipher`: the secrets broker, with its clients `cmd/cipher` and `cmd/cipher-helper`;
  `cmd/cipherd/README.md`, `cmd/cipher/README.md` and `docs/site/src/content/docs/broker/` at the repository root describe them.
  `cmd/cipher` builds `agent-secrets`, which requests a broker grant and execs one command with the secrets in that command's environment, never in the calling shell's environment.
  For a secret behind the broker's airlock, the command gets a placeholder instead of the real credential.
  The default placeholder prefix is `agent-secrets-placeholder-` (`internal/cipher/placeholder`).
  `cmd/cipher/airlock.go` sets the command's `HTTPS_PROXY` and proxy trust.
  `internal/cipher/proxy` inserts the real credential only into requests its rules allow.

- `internal/contracts`: envelopes and NATS subject names, whose topics and payloads for subscribers are in `docs/site/src/content/docs/dispatch/envoy.md` at the repository root;
  `listenerwire` holds the bodies of the listener's `/v1` API, which every Go client of the listener uses.

- `internal/cistore`: each pull-request head's CI record, whose settlement publishes the pull request's `checks` event.
  Dispatch's `internal/dispatch/cireconcile` records commit statuses from GitHub; the listener drops GitHub's `status` event, which names no pull request.
  A commit status is a separate entry from a check run with the same name, so a check run cannot retire that status (`internal/cistore/cistore.go`).

- `cmd/natstail` prints the envelopes on a NATS subject;
  `cmd/mcp` is the MCP bridge; `cmd/spec-check` and `cmd/architecture-check` judge a checkout's `.dispatch/` as Dispatch's importer does;
  `cmd/cipher-refgen` writes the broker's reference pages from doc comments.

- `deploy/`, `loadtest/` and `scripts/` each have a README; `docker/Dockerfile` builds the Envoy image and `docker/merge-window.Dockerfile` the merge window's conflict worker; `infra/` is a Go module of its own, with its own guide.

- `cmd/mcp` and `internal/mcpbridge` turn a configured MCP server's resource notifications into Envoy envelopes.
  WhatsApp delivery needs a configured `whatsapp` MCP server as that source, rather than a WhatsApp-specific listener webhook.

## The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the Dispatch API, document rooms, sign-in and the GitHub read proxy.
  It also serves the web app's build, `packages/dispatch/web/dist`, whose own architecture is `packages/dispatch/ARCHITECTURE.md`.

- Dispatch produces the `merge-window` check through `internal/dispatch/mergewindow`, not through the Legion daemon.
  `cmd/dispatch` starts `delivery.WindowReconcile.Run` and `mergewindow.Run` for configured `DISPATCH_MERGE_WINDOW_REPOS` with the GitHub App's private key.

- `cmd/dispatch` is the server's composition root: it reads its boot configuration from the environment and assembles the server.

- `internal/dispatch/routes` is the router: it mounts the API (`api.Register`, `internal/dispatch/api`), the `/auth/` routes, the GitHub proxy and the web app's files.

- A setting is a row declared through `declareSettingGroup` in its `cmd/dispatch/settings_<feature>.go` file, never an `os.Getenv`.

- A route is a file of its own in `internal/dispatch/api`, named by `internal/dispatch/routefile`.
  A `/api/v1` file holds one `declareRoute(routeDecl{...})`; a `/api/v2` file holds one `declareRow` of a `routeRow` (`internal/dispatch/api/routes_table.go`).
  New routes use `/api/v2` row files, `route_api_v2_<path>+<method>.go`, except test hooks.

- Two processes serve one database, and while a release rolls they are of two builds (`cmd/dispatch/README.md`, "Running more than one process" and "Two builds at once").
  So state that a later request needs lives in Postgres or in a signed cookie, never in one process's memory.

- An engine answer is shared only inside one request (`internal/dispatch/docs`).
  The Markdown round-trip checks keep the shared engine answers only until their parse, read-back, render and size check finish.
  An edit carries its strict read-back into the same transaction's reference index only when the indexed Markdown is byte-identical.

- The display trees, the list answers and the comment lists a process builds are each held to a share of the process's memory limit (`internal/dispatch/memorybudget`), and the process can build each of them again from Postgres.
  The next build of a kept comment list reads the comments marked since (`comment_list_marks`, `internal/dispatch/api/comment_list_rows.go`) and reads again the block each kept reply to a block shows.
  A kept list and a list's validator name the list's watermark, the transaction that last raised it, the start of the database server and the identity of the comment tables and their triggers (oids, relfilenodes, trigger and function rows).
  Two triggers let a watermark only rise and keep every mark, so a kept list is built from only while that stamp stands, and a database restored, truncated or rewritten under a running process, or a restarted one, gets each list built again.
  The marking triggers and the two guards fire in every session, `session_replication_role = replica` included, and while any of them fires in ordinary sessions only, as a data-only restore with `--disable-triggers` leaves them, no process keeps a list.
  A process that starts builds, one at a time and paced, the comment lists of the issues with a recent event and the most comments, so their first reads build from a kept list (`internal/dispatch/api/comment_list_warm.go`).

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- `internal/dispatch/text` reads Markdown syntax and references through `internal/dispatch/mdengine`, the editor's engine run in V8.
  `internal/dispatch/text/plain` is its leaf of byte and UTF-16 cuts, PostgreSQL-storable text and component ids: it imports the standard library alone.
  The model, the store's GitHub-read record and the architecture-note reader take those rules from `plain`, so the standalone check and connection-sizing commands link no Markdown engine.

- `internal/dispatch/refs` owns the block index's changed-version policy.
  It compares a block's reading in place through `pmdoc.ReadVersion`, which owns Markdown parsing and source ranges.
  Equal readings keep the block's changed version, including identical siblings whose candidate count matches the stored rows and whose readings agree.
  Unknown or ambiguous readings use the byte rule, with the existing `KeepRespelled` check still available when another renderer stored the block's changed version.
  A write that leaves its version owed records the version's block listing (`document_version_listings`), and `internal/dispatch/docs`'s reconciliation indexes owed versions in order, one per transaction, so each comparison is between a version and the one before it.
  A version with no listing, which only an earlier build writes, carries forward only the rows whose blocks read the same in their places there (`refs.CarryRows`), and every other row takes a new version.
  While a document's block index is owed, the references read of one of its blocks answers the changed version the reconciliation records or the owed version, never an earlier one (`refs.KeepUnchangedVersion`): it keeps the indexed row's version only where every version since the indexed one holds the block in the same bytes, as each write's listing (whose first block of that id is the one the reconciliation indexes), each carried listing (a carried row) or an earlier build's stored text (with no sibling that reads the same, as a paste of the block beside itself leaves) shows it, and answers the owed version otherwise.
  A pinned reference to one of its blocks, and the lens read of one, read the block as the owed version holds it: a block that version no longer holds is removed where the reconciliation will record its deletion, part of the latest version it indexes that holds the block (`refs.LatestHolder`), which the owed writes' listings show, since the reconciliation indexes no version an earlier build wrote without one.
  Both reads answer from what the server process holds of each version between the indexed and the owed one (`refs.VersionTexts`): each block's text sum from its listing or its stored text, keyed by that source, so a process reads each listing once.
  The read that parses an earlier build's version records its block sums in `document_version_sums`, which every later read in any process takes them from, so the deployment parses such a version once; the rows go once the index holds their version.
  `internal/dispatch/docs`'s reconciliation, which indexes no retired document, records those sums for a retired document's owed versions instead, and its log line counts the owed documents a read would still parse a version of (`owed_unlisted`).

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until somebody hands it to another person (`internal/dispatch/api/ask_asked_of.go`).

- Dispatch delivers a comment's role mention to its holder and retries undelivered mentions (`internal/dispatch/api/comment_delivery.go`).
  Senders need no separate liveness check or relay through the controller.

- A check carrying `ci_check` is proved by CI, not by an agent's result; Dispatch refuses such a result with `CHECK_PROVED_BY_CI` (`internal/dispatch/api/results.go`).

## The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`: the Pulumi plugin `pulumi-resource-envoy-infra`, whose components deploy Envoy, and the `envoy-infra` command (`seed` writes a NATS user's nkey seed into a secret store, `render` prints what the AWS components register, `routes` records a clustered hub's pods and checks its routes over its route authorization's rollout).

- The root `go.work` binds this module with `packages/daemon`, `packages/envoy` and `tools`.
  Go and Bazel resolve one version of each dependency across those four modules; there is no nested workspace.

- It imports packages of this module, `internal/bus` and `internal/contracts` among them, but builds apart from it.

- Each Envoy package that `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.
  The untagged test binaries link no Markdown engine either.
  The `natslive` tests of `infra/core` import `internal/dispatch/delivery`, whose `refs` and `specresults` dependencies link `pmdoc`, and also build the real Dispatch server with the host Go toolchain.
  Those live binaries need the pinned LLVM toolchain and the engine bundle; the Pulumi provider, the `envoy-infra` command and the infrastructure images keep `CGO_ENABLED=0`.

- A NATS subject Envoy sends gets an exported name in its owning package, such as `internal/bus`, `internal/contracts` or `legiontasks`.
  `natsgrant` builds permission sets from those names, and `infra/core` wraps them, so a client and its grant share one spelling.

- `infra/AGENTS.md`, "Writing a component", says how a component resolves its inputs, refuses an input and registers its resources.

## Dependency rules

- The envelope, the shared constants, the Dispatch tool specs and the typed-block schema come from `packages/contracts`: `packages/contracts/scripts/gen-go.ts` writes the `*generated.go` files of `listenerwire`, `internal/contracts` and `internal/dispatch/pmdoc`.

- A topic is compared only through `contracts.TopicForms`, never as one string: issue, agent and role subjects have an old and a project form.

- The Legion daemon (`packages/daemon`) is a Go module of its own, and Go's internal rule bars it from `internal/`.
  A package it needs sits at this module's root instead, as `listenerwire`, `steprecord`, `subjectforms` and `cipherclient` do; `cipherclient` re-exports, for that reason alone, the token client of `internal/cipherclient` and its readers of the broker's secret-request refusals (`LifetimeBound`, `GrantNeverEnds` and `SuccessorNotLater`, with their error types and codes).

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module's packages:

- `.dispatch/architecture/envoy.md`: Envoy, with the packages no child note claims.

- `.dispatch/architecture/envoy-listener.md`: the Envoy listener.

- `.dispatch/architecture/mcp-bridge.md`: the generic MCP ingestion bridge.

- `.dispatch/architecture/contracts.md`: the contracts, whose Go package is `internal/contracts`.

- `.dispatch/architecture/dispatch-server.md`: the Dispatch server, the parent of the notes below.

- `.dispatch/architecture/dispatch-api.md`: the API handlers.

- `.dispatch/architecture/dispatch-architecture.md`: the architecture importer.

- `.dispatch/architecture/dispatch-auth.md`: Dispatch sign-in.

- `.dispatch/architecture/dispatch-broadcast.md`: the multi-agent broadcast.

- `.dispatch/architecture/dispatch-delivery.md`: the delivery timeline's intake and reconcile.

- `.dispatch/architecture/dispatch-docs.md`: the Proof document service.

- `.dispatch/architecture/dispatch-duty.md`: the shapes of the background loops, and their leases.

- `.dispatch/architecture/dispatch-embedqueue.md`: the embedding queue of meaning search.

- `.dispatch/architecture/dispatch-events.md`: the event broker and the outbound Envoy client.

- `.dispatch/architecture/dispatch-legion.md`: the Legion daemon state Dispatch records.

- `.dispatch/architecture/dispatch-model.md`: the shared domain model.

- `.dispatch/architecture/dispatch-outbox.md`: the event outbox.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Proof document schema.

- `.dispatch/architecture/dispatch-redeliver.md`: GitHub webhook redelivery.

- `.dispatch/architecture/dispatch-refs.md`: the reference graph.

- `.dispatch/architecture/dispatch-store.md`: the Postgres store and its migrations.

- `.dispatch/architecture/dispatch-text.md`: text extraction and diff.

- `.dispatch/architecture/dispatch-textversions.md`: the keyword fill of past text versions.
