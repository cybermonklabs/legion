# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds four of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the Dispatch server, the secrets broker and the catch-up service of native delivery.
Agent sessions reach the first two through `@legion/envoy-client`; the daemon calls both and reads Envoy's stream.
`AGENTS.md` says how to work here, `docs/architecture.md` describes the transport and the listener's API, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The four share one module, which pins their dependency versions, and one image; the module is no component boundary, and a lint refuses Dispatch a new import of Envoy's internals (Invariants).

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  WhatsApp comes in through the MCP bridge (`cmd/mcp`) from an MCP server, not through a listener webhook.

- The webhook intake receiver (`cmd/intake-receiver`, `internal/intake/`) verifies raw GitHub and Slack webhook requests and stores each delivery in NATS JetStream before it answers, in the receipt form `internal/intake/delivery` writes and reads back; it delivers nothing to a session.
  `cmd/intake-receiver/README.md` holds its closed settings table, metrics, logs and lifecycle.
  It reads bodies against the body budget the listener also uses (`internal/bodybudget`) and boots through Envoy's service settings table (`internal/serviceboot`), and it links no listener, broker, CI store, Dispatch or GitHub client code.
  Its image holds only `envoy-intake-receiver` and its runtime and license files.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

- `cmd/catchup` with `internal/catchup`: the catch-up service of native delivery, a NATS Services program in two or more replicas that admits catch-up from `ENVOY_CATCHUP_REQUESTS`, reads mailboxes to a captured tail, keeps contexts and serves the stored reads; its requests, answers and records are in `listenerwire/catchup_generated.go`, generated from `packages/contracts`.
  Beside a session's verbs it serves a Legion daemon's trusted read, Dispatch's removal of a session's follow (`envoy.catchup.v1.unfollow.dispatch.<identity>`) and its read of a topic's native followers (`envoy.catchup.v1.follows.dispatch.<identity>`), each of which `natsgrant.Dispatch` lets Dispatch publish to for its own identity alone, and the operator's replay, and it answers each kind of caller only on a reply subject of that caller's family, the operator's under `natsgrant.OperatorInbox`.
  Dispatch reads catch-up's `served` key of `envoy_context_records` through `envoybus.ConnectCatchupServed`, by the one direct get of that key that `natsgrant.Dispatch` grants, and takes only catch-up's own marker as served.
  It reads the role service's predecessor chain (`ChainReader`), the sweep watermark of a role mailbox subject (`SweepWatermarkReader`) and each session's verified transition history (`ProfileHistory`) through interfaces that `cmd/catchup` binds to no reader, so the program answers every registration of a native session, tail check, inherited read and read of a role predecessor that only the watermark explains `unavailable`.
  The program serves nothing until Dispatch's `/healthz`, at `ENVOY_CATCHUP_DISPATCH_HEALTH_URL`, reports the native removal step on and fan-out's readiness, read through `fanoutready`, shows its partitions owned: it reads both at its start and again every 5 seconds until both hold, never after, and its readiness does not wait for them.
  Its start check reads fan-out's partition ownership through `fanoutready` (`internal/fanout/readiness`), the one reader of fan-out's readiness entry in `envoy_fanout`, at that bucket's stream leader.

- `internal/contextstate`: the pure reducer, `ResolveRegistration` and the restore's comparison of a head with a record.
  It sits below the serving adapters and outside `infra`, so every reader of a context's records decides from one copy of these rules; catch-up imports it.
  The resolver reads the head subject through its caller's reader and only as far as the rows it reaches need, so a confirmed registration resolves with no read of it and a context's churn does not raise the cost of the next change.

- `internal/githubevent`: the read of the repository a GitHub event names in its own payload, by the exact keys the session's plugin reads, and the one reader of a frame's top-level fields under that read.
  The edge relay and catch-up read a GitHub event's own repository through it, never from its subject: a subject writes a dot in a name as an underscore, so `acme/a.b` and `acme/a_b` publish on one subject.

- `internal/senderbudget`: the sender budget every path that sends for an agent session draws on, kept in one record per sender in `envoy_sender_budget`, changed only by a write conditional on its key's last sequence, so every replica counts one budget and a restart never refills it; catch-up's reserve and settle endpoints serve it.

- `listenerwire/native`, `presence` and `positions` are the shared contracts of native delivery: its wire contracts, its presence records and its session positions; Invariants holds their import and write rules.

- `nativeclient`: the public native Go session library.
  Its `Machine` takes inputs and emits effects without I/O; `Session` runs those effects on each context's NATS connection and calls the host for durable handling.
  A host may call `UnfollowInEachContext` from `Handle`, so the recovery's required `ReportGap` may run during that `Handle`; no other `Handle` or `ReportGap` of the context overlaps.
  That overlap holds only when the call runs on the `ctx` that `Handle` was given or one derived from it: with any other `ctx` the recovery waits for that `Handle`, which waits for the call.
  `ContextIsNew` and the other host methods keep their independent contracts.
  `modelreplay/nativeclient` drives the same machine with the delivery-promise model's traces.

- `natsdial` bounds connection attempts across DNS, addresses and the NATS handshake on the caller's clock.
  `publish` stores the daemon's state and agent-input publications under stable publication ids; `nativeclient` uses its `SessionSender` after reserving a session's sender budget.
  Publishers on one connection share subject-local ordering and immutable permission-error snapshots, because a NATS permission error identifies a subject, not a publication.
  The first publisher owns the connection's error handler; external handlers are installed before construction, and every publish to an actively managed subject goes through the coordinator.
  A bounded Flush/PONG frontier before the first call and after an uncertain call separates earlier errors from the next call without waiting for the asynchronous callbacks to run.
  A publisher sets no closed handler and leaves the shared registry when its connection closes, because the connection's owner may replace that handler or close without it running.
  A native session ends its link at any reconnect of its connection, a forced one included, because its subscriptions missed what the server sent while it was away; it dials again and reads a new tail before any frame.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views and writes counts from a replay of the default branch, not its patches.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and every process runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked, and a schema change made outside Dispatch's migrations to a counted table (a child table attached, a column swapped) or to a function the count calls marks nothing either: after either, the operator inserts `('everything', '')` into `backlink_pending`.
  A migration that changes a counted table's inheritance or columns, or a function the count calls, inserts that row in its last statement.

- An index no statement reads any longer is dropped by the store, in the release after the one that stopped reading it and only once every process of an earlier build has ended (`internal/dispatch/store/README.md`, "Retired indexes").
  Each process drops it concurrently in the background once it serves, never in a migration, since a drop waits for every transaction on its table and for the maintenance that holds it.
  A rebuild of the database's indexes must read the store's retired-index list and rebuild no index on it.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- The listener and Dispatch share `internal/mergestate`, the merge-state reads owed to pull requests with a subscribed session, kept in the `envoy_merge_state` bucket, which has no expiry.
  A push to such a pull request's head or base, a new subscription and the listener's store becoming ready owe a read; Dispatch's reader reads GitHub through the configured App client, and the listener stores each confirmed conflict once for each head on each subscribed session's own consumer.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- Dispatch reads the result of a check carrying `ci_check` from CI, and refuses an agent's (`CHECK_PROVED_BY_CI`); it refuses a `ci_check` naming `merge-bot` or `merge-window`, which prove no check (`INVALID_CI_CHECK`).
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since ci-ok is a roll-up of every job and a check names the job or target that proves it, and the newest ci-ok run from before then still decides a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`; the CI record keeps that run for the check states settler, `cistore.Check.BeforeCIOKEnd`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces; a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses, which the listener records none of, since a status names no pull request; with `ENVOY_GITHUB_CI_COPIES=on` it publishes a status's copy alone.
  A commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- Which `before_merge` checks of an issue apply to a pull request is one function, `internal/dispatch/checkapply`'s `ChecksForPR`, which the results read, the check states settler and the merge bot's gate call.
  A check that names branches applies to the pull requests on them, and one that names none to the pull requests on branches no check names.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- Where `DISPATCH_CLICKHOUSE_URL` is set, Dispatch applies Legion's event store schema to that ClickHouse at boot (`internal/dispatch/telemetry`, whose `REFERENCE.md` lists each table), in the background and under a Postgres advisory key of its own, so a ClickHouse that is down holds neither the boot nor the Postgres migrations.
  Dispatch writes two kinds of row there: the version row of each migration it applies, and at each boot each project's visibility, which the views every tailnet member reads keep private projects' rows out by.
  Every other row is the reader's: Redpanda Connect, on the configuration the schema ships, reads the owners' subjects of the bus through a JetStream durable for each stream, and the typed tables keep one row for each event under its owner's id, because the bus delivers at least once.
  The schema is the repository's, forward only, applied once per version, and records each version in `events.legion_schema_versions`.

### The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`, released on its own: the Pulumi plugin whose components deploy Envoy, and the `envoy-infra` command.

- Its import path lies under this module's, so it may import `internal/` packages such as `internal/bus`, but it builds apart.

- Each package `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

## Invariants

- The Envoy image (`docker/Dockerfile`) also builds `envoy-infra`, so a Kubernetes Job runs `envoy-infra buckets create` from the image a deployment already pins.
  Its build stage holds no copy of the root `go.work`, so it makes a workspace of this module and the Envoy module in `infra` alone, and the image's other binaries build from `packages/envoy/go.mod`.

- A session of a cohort that has not moved to the native path reads every message through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took: add no plain NATS subscription and no fallback.
  A session of a moved cohort reads only through the native path: its mailbox copies in `ENVOY_MAILBOXES`, and the catch-up service's reads and frames (`cmd/catchup` with `internal/catchup`).
  Delivery is at least once, and topics are not ordered against each other.
  The notification stream keeps non-CI messages for up to 72 hours, including while a session consumer is absent.
  With interest retention enabled, the session listener's retention durable keeps every non-CI message to that age; a CI copy is stored only while a consumer covers it, and leaves once every consumer that covers it acknowledges it, or with the last deleted consumer that wanted it.

- A role's holder is a session, and its claim names the holding process: a relaunch takes the role back once the old process stops renewing it.
  A role message goes only to the holder, never to the role topic's followers, and the holder's own echo is dropped.

- A session's state comes from its last registration alone.
  An `unresponsive` session keeps its claims, and messages wait for it.

- The listener's copy of the role claims serves lists; every act on a role reads the claim from the bucket, since the copy can lag it.

- A role's holder generation lives in one Cloud Storage object outside NATS (`rolegeneration`), which a recovery raises before the role service serves again.
  Every update is a compare-and-set on the object's Cloud Storage generation, so a write lands only on the copy it was decided from.
  The package imports neither NATS nor Pulumi, so a recovery runs it, through `envoy-infra roles generation`, with neither the store nor the role service up.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.

- A topic is compared only through `contracts.TopicForms`: issue, agent and role subjects have an old and a project form.
  The one exception is the publisher-source table (`native.PublisherSourceAllowed`), which compares the prefix of a copy's stored `Envoy-Origin-Subject` as written, not a topic, since an old and a project form of one topic can fall on different lanes.
  Reload hints use `contracts.IssueReloadHints`; it reads old-form follows through `CanonicalTopic` and old-only issue filters through `LegacyIssueFilter` before classifying their issue-subject matches.

- The envelope, the shared constants, the Dispatch tool specs, the block schema, the project token, the words and bounds of native delivery and the catch-up wire's types and field tables are generated from `packages/contracts`.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` does, which every Go client of the listener's `/v1` API uses.

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, receipt answers, the role receipt request, the role lease read and the token answer's fields) and imports the standard library alone.
  `presence` writes and reads presence records, and `positions` writes session positions, by a publish to the key's subject on a NATS connection and a read of its acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.

- `internal/contextstate` imports only the standard library, `listenerwire` and `listenerwire/native`: no package under `github.com/nats-io/`, no `internal/bus` and nothing of `infra`.

- Every catch-up attempt that writes `envoy_context_records` makes all its calls on the storage streams on the replica's one pinned connection, made with `bus.WithoutReconnect`, that stands at the attempt's start.
  A write held across a drop then ends with its connection and stores nothing, where on a connection that reconnects in place it could land after a restore of the bucket, at a revision the restore reused.
  Work that writes no context record and sends no message content stays on the reconnecting storage client, such as the queue's pull, the sender budget, the collector's scan, and the pull and acknowledgement of `catchup-retirements`.
  The context-record attempts, the dead-letter records, the sender notices, the witnesses and the confirmation records go on the pinned connection.

- Context-history scans use positive source progress and a consistent recovery epoch to prove their end: a missing message alone authorizes no replacement or repeated change.
  A mailbox read completes by reaching its captured tail or proving that no matching message remains through it, never from a consumer's pending count, which can lag the stream.
  An empty subject index proves absence, not expiry; only the context's watermark decides whether to report a retention gap.

- Dispatch's server reaches Envoy only through public packages, the contracts and published bus operations, and each of its packages imports only what its module note allows, except where `.golangci-boundaries.yml` lists an exclusion or `cmd/dispatch-modules/baseline.txt` holds a line: those files still import Envoy's internals, use the bus client's raw NATS handles or break the module order.
  CI's lint refuses a new break, in an excluded file as in any other.
  Run `go run ./cmd/dispatch-modules write` after a change that can change its outputs: it writes the markers under `internal/dispatch/tables/lint-packages/` and sorts the baseline.
  Where the change from the run's base, other than a move, changes one of the inputs that `.github/scripts/dispatch-modules-mode.sh` lists, CI runs `check --exact`, which fails where the markers or the baseline differ from write's.
  A build constraint that empties or fills a package while its directory keeps a non-test Go file gets plain `check`, which passes; the next pull request that gets `check --exact` fails on that marker.
  The committed `.golangci-boundaries.yml` holds nothing between the markers of its module rules and its baseline exclusions, so two pull requests that add a package do not both edit it.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

## Delegated credentials

- The secrets broker keeps verified pod-account evidence with each permanent session-to-registrar binding: the account and the URL of the issuer whose token verified it.
  Registration release ends the pod's own exchanges, not its registrar's authority to delegate for that session.
  Issuance checks the current account policy, that the account's entry names the stored issuer by the pod exchange's own rule (`identity.PodProvider.IssuerNamed`), the subject person's Dispatch hold and project visibility, and the entry's fixed session before its token-storage transaction.
  That transaction locks the permanent registration, refuses an account or issuer that changed meanwhile, and takes the ordinary claim on the subject's session name.

- `internal/ciphertoken` interprets the distinct delegated token shape and requires each service to opt in.
  Dispatch owns its route, body and project restrictions; the listener owns its direct-send restriction.
  A service that does not understand the shape refuses it rather than treating it as an ordinary session credential.

- Dispatch's existing actor record keeps the subject session as author and the acting daemon in `act`.
  Ownership and reviewer readers credit the subject, not the daemon.

## Decisions

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.

- `agent-secrets` runs one command with the secrets in its environment, never the shell's.
  For a secret behind the broker's airlock, the command gets a placeholder and a proxy that puts the real credential only into requests its rules allow, so the session never holds the value.

## Build and deploy

- `docker/Dockerfile` builds the Envoy image (the servers, `agent-secrets`, `event-jobs` and the web app), `docker/merge-window.Dockerfile` the conflict worker and `docker/intake-receiver.Dockerfile` the webhook intake receiver; `.github/workflows/release-envoy-listener.yaml` publishes all three from main.

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; the Compose deployment runs no catch-up service.
  `infra/README.md` deploys the image with Pulumi, and its `ClusteredNatsHub` runs catch-up, the one way it runs, as the Deployment `<n>-catchup` of two or more replicas.

- `infra/frontdoor-tailscale/` builds the image of Dispatch's tailnet front door, and `.github/workflows/frontdoor-tailscale-image.yaml` pushes `ghcr.io/cybermonklabs/legion/frontdoor-tailscale` from main, which a `gcp:Dispatch` deployment pins as `tailscaleImage`.
  It is upstream's Tailscale image with only tailscaled rebuilt, by upstream's own Go, from upstream's source plus one patch.
  Upstream's Serve proxy asks the app for gzip on behalf of a client that sent no `Accept-Encoding` and decodes the answer under the gzip `ETag`; the patch passes the client's `Accept-Encoding`, and the app's coding and validators, through unchanged.
  A move back to upstream's image breaks each conditional read of an answer with a strong `ETag` through the front door.

## Where to start

- `docs/architecture.md`, then `cmd/listener/main.go`.

- `cmd/dispatch/main.go` and `internal/dispatch/api/routes_table.go`.

- `cmd/catchup/main.go`, then `internal/catchup/service.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `envoy-intake.md`, `envoy-catchup.md`, `mcp-bridge.md` and `contracts.md` describe the listener, the webhook intake receiver, the catch-up service (`cmd/catchup`, `internal/catchup`, `internal/contextstate`, `internal/senderbudget` and, until fan-out has a note of its own, fan-out's readiness reader `internal/fanout/readiness`), the MCP bridge and the contracts.

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
