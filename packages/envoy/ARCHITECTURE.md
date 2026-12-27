# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds five of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the Dispatch server, the secrets broker, and the catch-up and fan-out services of native delivery.
Agent sessions reach the first two through `@legion/envoy-client`; the daemon calls both and reads Envoy's stream.
`AGENTS.md` says how to work here, `docs/architecture.md` describes the transport and the listener's API, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The five share one module, which pins their dependency versions, and one image; the module is no component boundary, and a lint refuses Dispatch a new import of Envoy's internals (Invariants).

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  WhatsApp comes in through the MCP bridge (`cmd/mcp`) from an MCP server, not through a listener webhook.
  `internal/rolenotice` builds the dead letter Envoy sends the session that published a role message Envoy dropped, with its summary and its text, under the listener's own identity (`ListenerDeadLetter`) or under a role service's complete notice id, `role-expired:<publication id>:<nonce>` (`ServiceDeadLetter`).

- The webhook intake receiver (`cmd/intake-receiver`, `internal/intake/`) verifies raw GitHub and Slack webhook requests and stores each delivery in NATS JetStream before it answers, in the receipt form `internal/intake/delivery` writes and reads back; it delivers nothing to a session.
  `cmd/intake-receiver/README.md` holds its closed settings table, metrics, logs and lifecycle.
  It reads bodies against the body budget the listener also uses (`internal/bodybudget`) and boots through Envoy's service settings table (`internal/serviceboot`), and it links no listener, broker, CI store, Dispatch or GitHub client code.
  Its image holds only `envoy-intake-receiver` and its runtime and license files.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

- `cmd/catchup` with `internal/catchup`: the catch-up service of native delivery, a NATS Services program in two or more replicas that admits catch-up from `ENVOY_CATCHUP_REQUESTS`, reads mailboxes to a captured tail, keeps contexts, serves the stored reads and confirms each project that turns private; its requests, answers and records are in `listenerwire/catchup_generated.go`, generated from `packages/contracts`.
  The stored-read subjects are no NATS Services endpoints: each replica holds one queue subscription to each of them, in the endpoints' queue group, for each leased rate slot it covers, so the servers hand it the share of the stored reads its slots give it, and a replica that covers no slot gets none.
  Beside a session's verbs it serves a Legion daemon's trusted read, Dispatch's removal of a session's follow (`envoy.catchup.v1.unfollow.dispatch.<identity>`) and its read of a topic's native followers (`envoy.catchup.v1.follows.dispatch.<identity>`), each of which `natsgrant.Dispatch` lets Dispatch publish to for its own identity alone, and the operator's replay, and it answers each kind of caller only on a reply subject of that caller's family, the operator's under `natsgrant.OperatorInbox`.
  The followers read finds candidates through the topic's follower and pattern index keys and checks each against its newest head.
  It writes only the registration witness required by the resolver and its replica's shared tail-check sync, and answers `unavailable` rather than omitting an unreadable candidate.
  Each page fits 524,288 encoded bytes, and each replica admits one read per topic in flight within a token bucket whose `ENVOY_CATCHUP_FOLLOWS_RATE` defaults to 40 page requests a second.
  Dispatch reads catch-up's `served` key of `envoy_context_records` through `envoybus.ConnectCatchupServed`, by the one direct get of that key that `natsgrant.Dispatch` grants, and takes only catch-up's own marker as served.
  It reads the role service's predecessor chain (`ChainReader`), the sweep watermark of a role mailbox subject (`SweepWatermarkReader`) and each session's verified transition history (`ProfileHistory`) through interfaces that `cmd/catchup` binds to no reader, so the program answers `unavailable` to every registration of a native session, tail check, inherited read and read of a role predecessor that only the watermark explains, and to Dispatch's removal of a follow of a session whose transfer key reads `activated`.
  The program serves nothing until three facts hold: Dispatch's `/healthz`, at `ENVOY_CATCHUP_DISPATCH_HEALTH_URL`, reports the native removal step on; fan-out's readiness, read through `fanoutready`, shows its partitions owned; and, while catch-up's marker does not stand on the `served` key, `envoy_context_records` holds no recovery record that lacks what dates a retirement.
  Such a record is an `envoy_recovery.*` entry of the bucket's metadata, above every record that carries `chain_cut`, that lacks `started_at` or names neither `replaced_stream_id` nor `chain_cut`: a restore wrote it before storage's restore wrote those fields, and the start check's log line names its key.
  The program reads all three facts at its start and again every 5 seconds until all hold, never after, and its readiness does not wait for them.
  Its start check reads fan-out's partition ownership through `fanoutready` (`internal/fanout/readiness`), using only the direct get of the readiness key in `envoy_fanout`, whose other keys include the secret `wake-key`.
  Any replica may answer the read; an older entry must meet the same freshness and ownership checks.

- `cmd/fanout` with `internal/fanout/service`: `envoy-fanout`, the fan-out service of native delivery, in two or more replicas, which copies each source of `ENVOY_NOTIFICATIONS` into the mailbox of each session context it reaches.
  A replica contends for each partition (`native.FanoutPartition`) that no live owner holds and runs each it acquires, each owner reading every source through its partition's durable on `ENVOY_NOTIFICATIONS`, with the pure `internal/fanout/protocol` core and `internal/fanout/store`.
  It reads `ENVOY_NOTIFICATIONS`, its own state in `envoy_fanout`, the contexts' records in `envoy_context_records`, the presence and position buckets through a reader durable of each partition, each project's repositories from Cipher and each project's visibility from Dispatch.
  It writes its copies and markers into `ENVOY_MAILBOXES` under both fences of their partition, `notifications.envoy.fanout.owner.<partition>` in `ENVOY_NOTIFICATIONS` and `notifications.envoy.mailbox.fence.<partition>` in `ENVOY_MAILBOXES`; its retirement requests and partition 0's authority and pass records into `ENVOY_NOTIFICATIONS` under the first; and partition 0's leading copy of each pass into `ENVOY_CONTROL`, under partition 0's fence there.
  It creates no stream, bucket or durable: it reads each store it uses at its start and reports a missing one unhealthy, naming it.

- Fan-out's marks: an agent's owner marks the agent's session while the agent is suspended, by a mark message on `notifications.envoy.mark.owner.<owner>.<sid>` in `ENVOY_NOTIFICATIONS`, which fan-out applies in source order with the session's mail.
  While the mark stands, fan-out keeps the session's contexts from retiring for absence and wakes the owner on its lane, `notifications.envoy.ownerwake.<owner>`, while mail waits.
  Fan-out alone writes the session's record, `mark.<sid>` in `envoy_session_marks`, so it reads the records by key and by listing and keeps no watch or durable on the bucket.
  It writes its own copy of each record into `envoy_fanout` before the record, and turns that copy into a tombstone when it deletes the record.
  It reconciles `envoy_session_marks` with those copies at each start and takeover and after a new identity of `envoy_session_marks` or `envoy_fanout`, so a restore of `envoy_session_marks` alone loses no mark or end that fan-out applied and brings back no record it deleted.
  A mark extends no expiry: each copy keeps the 72-hour `Nats-TTL` of its own write, each marker its own lifetime and the session's position its normal keep, since a suspended session's mail expires under Envoy's normal 72 hours and catch-up tells the session of the gap when it wakes.
  A full mark store stops no delivery: no copy and no takeover waits on a write to `envoy_session_marks` or `envoy_session_ends`.
  A checkpoint stays below a mark's source only until the mark's write has its outcome or the checkpoint batch's bound passes, and a full store answers the write at once with a refusal.
  While the reconcile's gate is shut, as it is after a new identity of `envoy_session_marks` or `envoy_fanout`, the gate holds only the acts that depend on the mark state, such as mark and end decisions, absence retirements, deletes in the mark stores and the wakes' re-store.
  Copies and checkpoints go on for every session meanwhile, since no copy depends on the mark state.
  An own-retirement end (c), which ends a mark once the session has retired its own contexts, applies only while catch-up keeps the retired contexts' heads, 72 to 74 hours after the retirement.
  A collected, absent or undecodable head is no evidence of retirement, so a mark whose end (c) fan-out reaches later stands until its owner or an operator ends it.
  Each hold on ends, a state in which a partition defers its end checks, counts in fan-out's lag from the partition's ends frontier, a time at or before every source whose end checks a hold defers.
  `ENVOY_FANOUT_MARKS` and the start guard decide only a new mark's answer: with either refusing, each end of a mark that stands still applies.
  Whether an end applies, whether the move back's retire is done and whether an end's wait counts as lag follow one reading of `wake-key`, the marks-on object and the mark stores (`internal/fanout/scan`'s `endsState`), since a mark that no end can reach keeps its session's mail for ever, and a wait that no lag counts is seen by no alert.
  Under a shut gate or for a session the reconcile holds, fan-out takes no end while its copies go on and `envoy_fanout_partition_lag_seconds` reads 0, so `envoy_marks_fanout_lag` reads that gauge and the lag on ends, and fires once either passes 48 hours, before catch-up's keep runs out.
  The frontier is kept in the partition's checkpoint record, as `ends_frontier_at`, and cleared only once the partition holds nothing, so no checkpoint passes a deferred source without it, and a restart or takeover keeps it.
  Fan-out's mark core, `internal/fanout/marks`, does no input or output: it reads no clock, store or series and starts no goroutine, so a checkpoint commit takes the frontier from it with no read that could fail or block the commit.

- `cmd/fanoutproto` runs either of the two native fan-out benchmark layouts: a notification scan per partition, or one read-once router with partition owners.
  Both use the pure `internal/fanout/protocol` core and `internal/fanout/store` for ownership, destination fences, atomic state checkpoints and recovery.
  The benchmark program opens only provisioned stores and durables; the load harness provisions its isolated stores before it starts either layout.
  The authority reader retries a broker 503 with a positive `Retry-After` within the project's existing read deadline, then keeps the last successful authority if the read still fails.

- `internal/contextstate`: the pure reducer, `ResolveRegistration` and the restore's comparison of a head with a record.
  It sits below the serving adapters and outside `infra`, so every reader of a context's records decides from one copy of these rules; catch-up imports it.
  The resolver reads the head subject through its caller's reader and only as far as the rows it reaches need, so a confirmed registration resolves with no read of it and a context's churn does not raise the cost of the next change.

- `internal/githubevent`: the read of the repository a GitHub event names in its own payload, by the exact keys the session's plugin reads, and the one reader of a frame's top-level fields under that read.
  The edge relay and catch-up read a GitHub event's own repository through it, never from its subject: a subject writes a dot in a name as an underscore, so `acme/a.b` and `acme/a_b` publish on one subject.

- `internal/senderbudget`: the sender budget every native path that sends for an agent session draws on, a token bucket kept in one record per sender in `envoy_sender_budget`, changed only by a write conditional on its key's last sequence, so every replica counts one budget and a restart never refills it; catch-up's charge endpoint serves it.

- `listenerwire/native`, `presence` and `positions` are the shared contracts of native delivery: its wire contracts, the presence, position and transfer keys among them, its presence records and its session positions; Invariants holds their import and write rules.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views and writes counts from a replay of the default branch, not its patches.

- `event-jobs git-facts`, in the same binary, also runs apart from the servers: it fetches each listed repository's default branch and pull request heads into a clone that its runs keep, and writes the merge, conflict, review-fix and approval facts that only git answers.
  After a repository's first run, it reads pull request facts from the event store alone.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  The one exception is `receivingBodies` (`internal/dispatch/api/request_key_received.go`), state a later request reads from one process's memory alone: the count of each keyed request body that process is reading, which `GET /api/v2/request-keys/{key}/received` answers to the caller the key belongs to.
  It is safe there because only the process reading a body can answer how much of it has arrived, no request needs that answer, and every other process answers 404, which tells a client nothing, so the client keeps the silence bound it had.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and every process runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked, and a schema change made outside Dispatch's migrations to a counted table (a child table attached, a column swapped) or to a function the count calls marks nothing either: after either, the operator inserts `('everything', '')` into `backlink_pending`.
  A migration that changes a counted table's inheritance or columns, or a function the count calls, inserts that row in its last statement.

- An index no statement reads any longer is dropped by the store, in the release after the one that stopped reading it and only once every process of an earlier build has ended (`internal/dispatch/store/README.md`, "Retired indexes").
  Each process drops it concurrently in the background once it serves, never in a migration, since a drop waits for every transaction on its table and for the maintenance that holds it.
  A rebuild of the database's indexes must read the store's retired-index list and rebuild no index on it.

- Only required migrations gate readiness.
  Deferred index builds run after the server starts serving, without holding the advisory lock another server needs to prepare its schema.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- The listener and Dispatch share `internal/mergestate`, the merge-state reads owed to pull requests with a subscribed session, kept in the `envoy_merge_state` bucket, which has no expiry.
  A push to such a pull request's head or base, a new subscription and the listener's store becoming ready owe a read; Dispatch's reader reads GitHub through the configured App client, and the listener stores each confirmed conflict once for each head on each subscribed session's own consumer.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- A table derived from other rows is kept from a change source that already carries each change - an owed table its writers' triggers fill in their own transactions, a NOTIFY, a cursor - by a loop that source wakes, which also runs a pass at boot and after each LISTEN of the process's listener hub, since Postgres replays no notification sent while nothing listened.
  Each such loop's wake is registered on that hub in `cmd/dispatch`'s `configureWakes`, before the hub runs, and passed to the loop, so the wiring of every loop is in one place and a test hands a loop wakes of its own.
  A timer stays only to check liveness at constant cost, never to rescan or rebuild what a change source can name.

- Dispatch reads the result of a check carrying `ci_check` from CI, and refuses an agent's (`CHECK_PROVED_BY_CI`); it refuses a `ci_check` naming `merge-bot` or `merge-window`, which prove no check (`INVALID_CI_CHECK`).
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since ci-ok is a roll-up of every job and a check names the job or target that proves it, and the ci-ok runs from before then still decide a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`): the one selection of a check's runs holds the rule for the results read, the check states settler and the merge gate alike (`internal/dispatch/cichecks`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces; a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses; the listener records the statuses its App's webhook delivers, the terminal ones, onto the records it holds of their commit, since a status names no pull request, and with `ENVOY_GITHUB_CI_COPIES=on` it publishes those statuses' copies.
  A commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- Dispatch's CI intake writes a Postgres CI record from copies on the GitHub lane, using the `dispatch-ci` durable on the notification stream.
  The intake binds an existing durable without deleting or changing it, because an interest-retention stream can remove unread copies when a consumer is deleted.
  Only the intake writes the CI record: the repair (`internal/dispatch/cievents/repair.go`, run by the delivery reconcile's pass) reads from GitHub the one object a later event proves owed and publishes GitHub's answer on the lane for the intake to apply, so a repair and a delivery of one object are ordered by the record's one rule, never by which arrives first.

- Which `before_merge` checks of an issue apply to a pull request is one function, `internal/dispatch/checkapply`'s `ChecksForPR`, which the results read, the check states settler and the merge bot's gate call.
  A check that names branches applies to the pull requests on them, and one that names none to the pull requests on branches no check names.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.

- Dispatch sends each `controller.feed` copy only to the project's controller role.
  It publishes no copy on an owner topic, issue route or follower's subject.
  A feed waits in Dispatch's outbox for a live holder, without taking a copy on the role's expiring kept lane.
  Each project's feeds use an outbox owner key apart from its ordinary events, so a vacancy cannot hold up those events.
  A new claim wakes that project's pending feeds; the outbox's ordinary retries still run if the claim wake is missed.
  An unread takeover copy that the listener reports expired waits in Dispatch under its takeover key, not a second expiring keep.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- Dispatch runs the push sender under one renewable hold, woken by event commits and a timer.
  It records waiting asks and their deliveries together, then checks the Inbox rule again before sending to a device.
  First-device enrollment records the asks already waiting on that person without sending them.
  Enrollment and the sender's comparison take the same transaction lock, so asks that begin waiting after enrollment are not mistaken for that baseline.
  The notification's data carries the waiting list and its read timestamp, so the worker can use them whether a browser delivers raw push data or a proposed notification.
  A delayed push never closes or replaces a newer notification.
  The worker silently re-shows the newer one when the tags match.

- Where `DISPATCH_CLICKHOUSE_URL` is set, Dispatch applies Legion's event store schema to that ClickHouse at boot (`internal/dispatch/telemetry`, whose `REFERENCE.md` lists each table), in the background and under a Postgres advisory key of its own, so a ClickHouse that is down holds neither the boot nor the Postgres migrations.
  Dispatch writes two kinds of row there: the version row of each migration it applies, and at each boot each project's visibility, which the views every tailnet member reads keep private projects' rows out by.
  Every other row is the reader's: Redpanda Connect, on the configuration the schema ships, reads the owners' subjects of the bus through a JetStream durable for each stream, and the typed tables keep one row for each event under its owner's id, because the bus delivers at least once.
  The schema is the repository's, forward only, applied once per version, and records each version in `events.legion_schema_versions`.

### The NATS account layout

- `natslayout` declares each step of the hub's move out of NATS's global account: the step's accounts, where each identity sits, the imports and exports between them, and the server tag that names the step.
  It is the one source of the layout: Cipher's callout places a client by the step its server's tags name, `infra/core` renders a step's accounts from it, and the writer hold's command reads the same declaration.

- `natslayout/reviewed` holds the reviewed data that judges a declaration: the placements, the family table and its classification, the closed lists and the fixture writer grants.
  It is written apart from the code it judges and imports nothing of `natslayout`, so a change to that code cannot move the expectation with it.

- `natslayout/verify` derives each refusal of a declaration, naming its rule, from the declaration, its occupants' grants and its streams' captures.
  It decides nothing at run time: `infra/core` runs it before it writes a step, and the layout's tests run it on the declaration.
  At the containment step it judges `reviewed`'s cut writer sets, the grants each cut leaves its writers, not the rendered listener grants, which hold more.

- `natscensus` reads what every declared server holds, its connections and its accounts' graphs, through the system account, for the writer hold's census, and judges none of it.

- The hub's authorization assembly in `infra/gcp` owns the refusal of a static user whose rules admit a protected subject, a stream barrier or a flow-control form; `core`'s generic validation of an authorization, which `aws:NatsService` also takes, refuses no such user, and the ECS NATS service renders only the rules its deployment writes.

### The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`, released on its own: the Pulumi plugin whose components deploy Envoy, and the `envoy-infra` command.

- Its import path lies under this module's, so it may import `internal/` packages such as `internal/bus`, but it builds apart.

- Each package `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

- `core` imports `natslayout` and its verifier, since a layout ships at the envoy-infra pin that applies it.
  The verifier brings `nats-server/v2/server` (`SubjectMatchesFilter`, `NewSubjectTransformStrict` and `IsValidPublishSubject`) into the plugin and `envoy-infra` alone, and `natslayout` brings `listenerwire/native` into the plugin's build.

- `core` also imports nats-server's `conf` to parse the one input of the deny digest, a hub's `auth.conf`.
  The digest holds each static user's name and nonempty deny set alone, the held marker riding its own pod-template annotation and the step the callout annotation, so a step or the held marker alone leaves it unchanged.
  Custom static grants stay supported: a user passes with denies that cover what its allow admits.
  The proof of effective flow-control protection after an apply is the writer hold's, never the pre-apply reads' or their digest's.

- `infra/aws-provider/` builds a corrected Pulumi AWS plugin from pinned upstream sources.
  `.github/workflows/release-envoy-infra.yaml` publishes its platform archives and corresponding source under a release tag of their own, with checksums and provenance.
  The consumer's explicit AWS provider selects that plugin's version and download URL; the component only inherits the provider and refuses any other version.

- `infra/eventstore` renders Legion's event store with no cloud's types: the ClickHouse server's files, its logins, the Keeper ensemble's file of a store of several replicas, the backup job's script and login, and the bus reader's configuration and environment.
  Each cloud's component turns them into that cloud's resources, so every cloud's store runs the same files, and the reader runs the configuration Legion's store tests run (`internal/dispatch/telemetry`).

## Invariants

- The Envoy image (`docker/Dockerfile`) also builds `envoy-infra`, so a Kubernetes Job runs `envoy-infra buckets create` from the image a deployment already pins.
  Its build stage holds no copy of the root `go.work`, so it makes a workspace of this module and the Envoy module in `infra` alone, and the image's other binaries build from `packages/envoy/go.mod`.

- A session of a cohort that has not moved to the native path reads every message through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took: add no plain NATS subscription and no fallback.
  A session of a moved cohort reads only through the native path: its mailbox copies in `ENVOY_MAILBOXES`, which fan-out (`cmd/fanout`) copies there from `ENVOY_NOTIFICATIONS` under the owner fences of the session's partition, and the catch-up service's reads and frames (`cmd/catchup` with `internal/catchup`).
  Delivery is at least once, and topics are not ordered against each other.
  The notification stream keeps ordinary notifications and any session CI references and receipts for up to 72 hours, including while a session consumer is absent.
  With interest retention enabled, the session listener's retention durable keeps these messages to that age.
  `ENVOY_CI_COPIES` stores full GitHub continuous integration bodies and oversize markers for up to 12 hours.
  `ENVOY_CI_RECEIPTS` stores a body-free receipt for Dispatch for up to 72 hours.
  Only deliveries matching a durably registered `ci` follower also produce a reference and receipt on the notification stream.
  The session listener resolves the reference without changing the session's resume position or opening a second consumer.

- A task subagent has an exact private agent subject on its parent's consumer, not a separate login.
  For a direct send, the listener checks the parent's credential and the child's exact registered subject.
  A child subject confers no subscription to siblings or to a parent that did not register it.

- Fan-out's control path keeps its leading records in `ENVOY_CONTROL`, apart from `ENVOY_NOTIFICATIONS`, the store that the message load fills: partition 0's leading copy of each authority pass and partition 0's second fence live there.

- A role's holder is a session, and its claim names the holding process: a relaunch takes the role back once the old process stops renewing it.
  A role message goes only to the holder, never to the role topic's followers, and the holder's own echo is dropped.
  Each claim carries a holder epoch that only a change of holder raises and that never goes down or repeats for its role; Envoy carries it so that Dispatch and the daemon can check a former holder's effects against it, and each listed Envoy route refuses an older stated epoch as `superseded`.
  An answer carries a claim's epoch only where it names that claim's holder, so an edge listener tells no epoch of a holder it hides.

- A session's state comes from its last registration alone.
  An `unresponsive` session keeps its claims, and messages wait for it.

- A session's interest row is deleted only once the session is gone, save a row this build cannot decode, which a removal of every topic deletes: a removal that empties a row stores it with no topics.
  Every registration stores the session's own agent subject, so a row with no topics is a session that follows nothing, which every reader that decides delivery takes as no row: it names no listener that owns the session's direct messages.
  So a row missing while the session is not gone is one the bucket lost, or one this build could not decode, and a rebuild of the session consumer's filter holds on it: the filter stays and no pull starts until the row is stored again or the session is gone.
  The hold sends the session's next registration to the full path, which stores the row: the unchanged path decides from the listener's copy of the bucket, and a copy that missed the loss would keep the row unstored and the hold open.

- A handover gives a replaced session's mail only to a session whose known-session record names the same principal as the replaced session's.
  A replaced session with no record gives no access: its handover waits with nothing copied, and the successor is told, until a record shows that link or the handover's life ends.

- The listener's copy of the role claims serves lists; every act on a role reads the claim from the bucket, since the copy can lag it.

- The topology provisioner owns `envoy_private_projects`; Dispatch alone writes one key per private project and the completion marker `synced`.
  Every listener but an edge listener holds each broker token to the private projects it names from a synced listing.
  Before its first synced listing, a listener treats a missing or unsynced bucket as absent and reads no project as private, because there is no complete list to enforce.
  A refused read is unknown even before that listing, and a missing, unsynced or refused bucket after it is unknown until another synced listing.
  Other failed reads keep the last list for 30 seconds, after which the listener refuses acts for projects the token does not name.
  A failed read after an absent reading, a missing or unsynced bucket before the first synced listing, leaves no list at once.
  The relay holds a session by its registration entry in the session registry, which every replica reads through its own watch-fed cache, never by what the replica that took the registration remembers, since one task relays every session consumer of a machine; a credential another replica writes takes effect on a replica once its cache receives it, and the registry is eventually consistent by design rather than fenced to the leader for each frame.
  An entry or a known-session record that records no scope, one an earlier build wrote or rewrote, is held as a private project's the token does not name while such a project exists, so a rolling deploy fails closed rather than open: each carries the time of the write that recorded its credential, which an earlier build's write leaves behind.
  A role claim records its credential only once it lands, on the entry and, for a broker token, on the known-session record, so a stopped session is judged by the token that last claimed with it; both writes land only while the entry carries the admission token and registration time of the claim's own refresh.
  A registration refused for a private project's topic while the leader confirms the session's interest row missing narrows the entry's projects to those its token names before it answers, so every relay withholds such a project while the hold keeps its topic in the consumer's filter, and an entry it leaves with none reads as one whose scope nothing recorded, never as a token of no project's, which every token is shown; the write lands only while the entry carries the admission token, broker-token mark and projects its first read found, so a registration admitted since, or a role claim's credential naming other projects recorded since, keeps its own token's projects.
  A clean stop judges its conditions on one live revision, copies that revision's credential and admission token onto the record only while the leader still holds that revision, whatever registration the record names, and deletes that same revision, fenced on it, so the record always holds the scope of the revision deleted and never an older revision's over a newer registration's; a claim whose record write comes after that delete lands only where the record names its registration's token, so a newer registration keeps its own credential.
  Two Dispatch processes write the bucket at once with no lease; a write that deleted a key reads the private projects again, lists the bucket after that read, and puts each key of that read the bucket lacks, so a project private at a write's last read holds its key once that write and every write that deleted it before that read have ended.

- A role's holder generation lives in one Cloud Storage object outside NATS (`rolegeneration`), which a recovery raises before the role service serves again.
  Every update is a compare-and-set on the object's Cloud Storage generation, so a write lands only on the copy it was decided from.
  The package imports neither NATS nor Pulumi, so a recovery runs it, through `envoy-infra roles generation`, with neither the store nor the role service up.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.

- A topic is compared only through `contracts.TopicForms`: issue, agent and role subjects have an old and a project form.

- The envelope, the shared constants, the Dispatch tool specs, the block schema, the project token, the words and bounds of native delivery and the catch-up wire's types and field tables are generated from `packages/contracts`.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` does, which every Go client of the listener's `/v1` API uses.

- A role dead letter is built only by `internal/rolenotice`, which imports `internal/contracts` alone, so it links no NATS.
  It bounds every letter's encoded body (`MaxBody`) and is the one decoder of a sender notice, so a reader takes the bound from it and keeps no copy of the rule.
  `cmd/listener` and `cmd/role-notice-probe` import it, and a role service, which this module does not hold yet, is to import it too, rather than `cmd/listener`, and render no letter of its own.
  Nothing imports `cmd/role-notice-probe`.

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, receipt answers, the role service's chain request and answer, the role lease read and the records of a session's mark) and imports the standard library alone.
  `presence` writes and reads presence records, and `positions` writes session positions, by a publish to the key's subject on a NATS connection and a read of its acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.

- `internal/contextstate` imports only the standard library, `listenerwire` and `listenerwire/native`: no package under `github.com/nats-io/`, no `internal/bus` and nothing of `infra`.

- Every catch-up attempt that writes `envoy_context_records`, and every attempt of fan-out's registration confirmation, makes all its calls on the storage streams on the replica's one pinned connection, made with `bus.WithoutReconnect`, that stands at the attempt's start.
  Every write fan-out makes to `envoy_session_marks` goes on that pinned connection too.
  A write held across a drop then ends with its connection and stores nothing, where on a connection that reconnects in place it could land after a restore of the bucket, at a revision the restore reused.
  Work that writes no context record and sends no message content stays on the reconnecting storage client, such as the queue's pull, the sender budget, the collector's scan, and the pull and acknowledgement of `catchup-retirements`.
  The context-record attempts, the dead-letter records, the sender notices, the witnesses, the confirmation records and the writes of a predecessor's progress go on the pinned connection.
  The witnesses and the confirmation records are stored in ENVOY_CONTROL, beside the leading copies of the pass records.
  Frames, including inherited reads and replay, and stored-read and daemon-read answers go only on separate `catchup-answer` sending connections.
  Each sending connection never reconnects and sends nothing until it has passed its own hub check, read a positive remaining user expiry no longer than `contracts.CatchupSendingLife`, and stored a newly acknowledged witness on its pinned connection.
  Its user expires at most `contracts.CatchupSendingLife` after its server admitted it: Cipher signs a `catchup-answer` user to the earlier of its token's expiry and the authorization request's `iat` plus that life (`internal/cipher/natscallout`), while the replica's expiry read only checks the life that remains, and sets no limit of its own.
  Its expiry inbox is unsubscribed and flushed before it sends.
  Renewal starts at half `contracts.CatchupSendingLife`, unless the user's earlier expiry has already ended the connection.
  A refused replacement leaves a still-usable sender serving.
  Loss of the last usable sender removes endpoints, discovery answers and rate slots until admission succeeds again.

- Catch-up applies a project's visibility from the leading copies of the pass records in ENVOY_CONTROL, where its witnesses and confirmation records live, never from the pass records of ENVOY_NOTIFICATIONS.
  A replica applies the copies in stream order under one identity of ENVOY_CONTROL, and starts again from the newest copy when that identity changes, so a witness or a confirmation record names only a copy that the replica has applied.
  The confirmation writer observes a copy only after matching identity reads and application, and ages each read on the process-monotonic clock.
  It stores the newest eligible copy after L + M on the pinned connection, independently of serving and renewals; an unreadable confirmation record permanently stops serving, sending and record stores.
  The record confirms to Dispatch's switch to private that every replica applies the copy it names: each sending connection that could have sent under an earlier copy has ended, since its user expired within L of its admission and its server stopped reading it within M after that.

- Catch-up admits stored reads only at the rate of the leased slots `q.0` to `q.71` of `envoy_context_records` that a replica holds inside their cutoffs, and every read and write of a slot goes on the pinned connection.

- Context-history scans use positive source progress and a consistent recovery epoch to prove their end: a missing message alone authorizes no replacement or repeated change.
  A mailbox read completes by reaching its captured tail or proving that no matching message remains through it, never from a consumer's pending count, which can lag the stream.
  A read that runs under the read bound D alone, a queued request's or the operator's replay's, asks again for each leader read that no leader answers until D (`bus.AskAgain`): a server that has lost a stream's leader can leave a request unanswered for good.
  A write is never sent again so, and a pull that no server answers ends its reader, since its consumer may have counted lost copies as delivered.
  An empty subject index proves absence, not expiry; only the context's watermark decides whether to report a retention gap.

- Bazel's Go analysis checks Dispatch’s imports of Envoy internals and selections of raw bus handles in each production package.
  An existing exception names the exact import or member and its issue in a `//envoyboundary:allow` directive above that file’s `package` declaration.
  It does not exempt other imports or members in the file.
  Module notes separately govern imports between Dispatch packages; `cmd/dispatch-modules/baseline.txt` records existing exceptions to that order.
  Run `go run ./cmd/dispatch-modules write` after a change that can change its outputs: it writes the markers under `internal/dispatch/tables/lint-packages/` and sorts the baseline.
  Run `check --exact` to compare markers and the baseline with `write`'s output; the plain check allows a build constraint to change which files are active.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

- A service on the hub serves only while `bus.HubGate` passes the build of the server each of its connections is on against `natsversion`'s hub rule, which names the nats-server builds that carry the fix of nats-server's `LoadLastSeq` fault and the services it checks ahead of a minimum.
  nats.go keeps no `git_commit`, so the bus's dialer keeps the first INFO line of every socket it dials, and a connection the bus did not dial cannot be checked.
  The rule lives in `natsversion`, a root package, so the daemon's module can read it too.

- With no layout step, the hub's render and Cipher's placement are the single-account ones: the render declares no account and carries no step tag, and every client but the hold census's user sits in the account `BROKER_NATS_ACCOUNT` names.

- Only the hold census's grant names a `$SYS` subject, beside the exact publish of `$SYS.REQ.USER.INFO` that `natsgrant.NamesSystemSubject` lets a grant hold, and only its user, `hold-census`, sits in `$SYS`, admitted only while the writer hold is held.

- Every grant `natsgrant` builds refuses each of the three role-lease keys its publish allow overlaps, but the held operator's own held rows on a key under a hold.
  `natsgrant.HeldAPI` does not take the rule: it keeps the denies of the grant it is given and adds none of the keys', so its held grant refuses a key only where that grant does.
  The hub's render refuses no static user over them; `envoy-infra barrier-read --role-lease-keys` refuses one that admits a key.

- No message reaches two service imports of one account, but those of a listed disjoint pair.
  A JetStream API request that a JetStream-enabled account imports from another account, other than a direct get or a pull's next, crosses under a `$JS.<alias>.API.` alias whose token no JetStream domain in reach uses, so adding a JetStream domain or a leaf node re-judges every alias.

- The intake receiver sits alone in `INTAKE`, whose families cross only from there into the account that holds each store.
  `catchup-store` sits alone in `CATCHUP_STORE`, which imports only the calls of the declaration's catch-up storage input and `$JS.API.INFO`; production's input is empty, so it has no storage import.
  The verifier judges those rows against the family table but reads only the captures the code declares.
  Neither account has JetStream, and each reaches its stores only through same-name service imports from the account that holds them.
  At the containment cut no account but `INTAKE` or `CATCHUP_STORE` and the store account's reader account imports a call of those stores, and `CLIENTS` imports none.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.

- ENVOY_CONTROL, a store today's clients do not reach, sits in `JETSTREAM` at the first hold and in `STORE` at the containment cut, where `CLIENTS` imports of it only Dispatch's two leader reads, `$JS.API.STREAM.INFO.ENVOY_CONTROL` and `$JS.API.STREAM.MSG.GET.ENVOY_CONTROL`.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach it, as they reach every store there.
  No allow of Dispatch's grant reaches a direct get of it, and from the containment cut no import into an account that holds Dispatch, fan-out or `catchup-store` does: the verifier's rule `control-direct-get` refuses each.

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

- `docker/Dockerfile` builds the Envoy image (the servers, `agent-secrets`, `envoy-probe`, `event-jobs` and the web app), `docker/merge-window.Dockerfile` the conflict worker and `docker/intake-receiver.Dockerfile` the webhook intake receiver; `.github/workflows/release-envoy-listener.yaml` publishes all three from main.
  `cmd/role-notice-probe` stores the dead letters `internal/rolenotice` builds from controlled facts, for the role proof's notice-meaning capture alone (`scripts/e2e/envoy-role-proof.sh capture --kind notice-meaning`): no image, release or installation carries it.

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; the Compose deployment runs no catch-up service.
  `infra/README.md` deploys the image with Pulumi, and its `ClusteredNatsHub` runs catch-up, the one way it runs, as the Deployment `<n>-catchup` of two or more replicas.

- A restore of the role bucket `envoy_roles` runs `envoy-listener raise-holder-epochs` after the restore and before any listener serves the restored store, so no epoch answered before the restore is answered again.

- `infra/frontdoor-tailscale/` builds the image of Dispatch's tailnet front door, and `.github/workflows/frontdoor-tailscale-image.yaml` pushes `ghcr.io/cybermonklabs/legion/frontdoor-tailscale` from main, which a `gcp:Dispatch` deployment pins as `tailscaleImage`.
  It is upstream's Tailscale image with only tailscaled rebuilt, by upstream's own Go, from upstream's source plus one patch.
  Upstream's Serve proxy asks the app for gzip on behalf of a client that sent no `Accept-Encoding` and decodes the answer under the gzip `ETag`; the patch passes the client's `Accept-Encoding`, and the app's coding and validators, through unchanged.
  A move back to upstream's image breaks each conditional read of an answer with a strong `ETag` through the front door.

## Where to start

- `docs/architecture.md`, then `cmd/listener/main.go`.

- `cmd/dispatch/main.go` and `internal/dispatch/api/routes_table.go`.

- `cmd/catchup/main.go`, then `internal/catchup/service.go`.

- `cmd/fanout/main.go`, then `internal/fanout/service/service.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `envoy-intake.md`, `envoy-catchup.md`, `mcp-bridge.md` and `contracts.md` describe the listener, the webhook intake receiver, the catch-up service (`cmd/catchup`, `internal/catchup`, `internal/contextstate`, `internal/senderbudget` and, until fan-out has a note of its own, fan-out's readiness reader `internal/fanout/readiness`), the MCP bridge and the contracts.

- `envoy-infra.md`: the Pulumi components of `infra/` and the `envoy-infra` command.

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
