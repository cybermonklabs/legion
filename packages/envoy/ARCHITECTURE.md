# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds three of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the Dispatch server and the secrets broker.
Agent sessions reach the first two through `@legion/envoy-client`; the daemon calls both and reads Envoy's stream.
`AGENTS.md` says how to work here, `docs/architecture.md` describes the transport and the listener's API, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The three share one module, which pins their dependency versions, and one image; the module is no component boundary, and a lint refuses Dispatch a new import of Envoy's internals (Invariants).

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  After a binding loss, session relays resume only after a read confirms the listener's own binding, with new bind evidence for that gain.
  A successful repair that leaves only missing copied buckets resets the restart count and keeps reporting them, since a listener never recreates a bucket it copies.
  WhatsApp comes in through the MCP bridge (`cmd/mcp`) from an MCP server, not through a listener webhook.

- The webhook intake receiver (`cmd/intake-receiver`, `internal/intake/`) verifies raw GitHub and Slack webhook requests and stores each delivery in NATS JetStream before it answers, in the receipt form `internal/intake/delivery` writes and reads back; it delivers nothing to a session.
  `cmd/intake-receiver/README.md` holds its closed settings table, metrics, logs and lifecycle.
  It reads bodies against the body budget the listener also uses (`internal/bodybudget`) and boots through Envoy's service settings table (`internal/serviceboot`), and it links no listener, broker, CI store, Dispatch or GitHub client code.
  Its image holds only `envoy-intake-receiver` and its runtime and license files.

- The role service (`cmd/role-service`, `internal/roleservice`) serves authenticated role reads, sends and trusted-executor completions over two separate non-reconnecting NATS connections (`role-rpc` and `role-storage`), each bound to one serving attempt and one `rolegeneration` authority.
  Its pure state machine lives in `rolelease`, its attempt-bound JetStream adapters and bounded delete-marker collector live in `internal/roleservice/jsstore` and `internal/roleservice/markers`, and its agent-session send budget shares `internal/senderbudget` on `envoy_sender_budget`.
  Before a role's first lease, the service records immutable no-lease actions and delegates execution to all-project listeners (`cmd/listener`), which fence legacy role payload writes through `roleturn` and settle through the completion route.

- Each listener's executor owns a separate, non-reconnecting physical connection per attempt, using the listener's identity.
  Its turn, holder-policy and copy reads, payload and binding writes, completions and replies remain on that connection; loss cancels accepted work rather than transferring it to the next attempt.
  At the role-control cutover, this connection also owns role-lane forwarding, retained-copy sweeps and takeover payload writes, each within the role's protected turn.
  Ordinary connections stop those writers; a session relay records a missing frame takeover and retries, acknowledging only after the executor's exact frame copy is stored on its kept lane.
  A per-frame takeover copies only its named source sequence, preserving the original retention anchor without extending ordinary takeover age limits.
  The account layout carries execution from `ROLE` to `CLIENTS` and its static reply prefix back through exact same-name core stream imports, so neither crossing rewrites the reply.
  Only a verified all-project listener executor may subscribe to that execution queue or publish those replies; a wider static allow must deny both families in both directions.
  Listener, listener-host, webhook-listener, webhook-listener-host and Edge grants may request claims and releases only under their own listener id; these requests confer no executor or lease-read authority, and Host and Dispatch receive none.
  The storage-only `ROLE` account may publish the shared Legion wake through its own same-name service import, not a project wake.
  A legacy claim reset owns another fresh non-reconnecting connection, preserves the leader-read holder bytes or epoch marker, and returns only its acknowledged frozen snapshot.
  An unknown acknowledgement or changed stream history supplies no snapshot; the reset fences old conditional writes but does not stop an issuer from reading again.
  The shared legacy-source census certifies a fixed notification-stream interval and retains unknown agent candidates, because a released or reaped holder need leave no membership record.
  Candidate presence proves neither role ownership nor import eligibility; a failed required read returns no census.
  An unreadable kept copy or an agent copy that names the role and cannot be read whole refuses only that role, while an unreadable agent copy naming no role is passed over, counted and logged by subject and sequence without altering the stream.
  Ordinary listener delivery keeps its own connection and recovery, so an unavailable or unauthorized executor does not disable legacy routes.

- Accepted role-service settling work shares one attempt-owned full-store hold per physical stream, across request continuations and start/minute passes.
  Capacity comes from a leader's finite byte limit and stored-byte count; only increased positive room releases the oldest waiting work, which rereads durable state before deciding again.
  An ended caller does not erase accepted work, but an ended serving attempt never transfers its connections or continuations to the replacement.
  Clearing a pending expiry, loss or refusal and settling its stored SEND share one revision-guarded lease-bucket batch, so a crash cannot erase the pending decision before the SEND records completion.
  For a stored SEND, a pending wake holds that batch even when the sender notice is already stored.
  Unlisted public-project reach comes only from a fresh restricted Dispatch classification under the role service's own credential, not the listener's private-project list or a cached answer.
  The dedicated client binds to the configured direct, Unix-socket or SOCKS transport without redirect, environment proxy or fallback to another route.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views and writes counts from a replay of the default branch, not its patches.

- `event-jobs git-facts`, in the same binary, also runs apart from the servers: it fetches each listed repository's default branch and pull request heads into a clone that its runs keep, and writes the merge, conflict, review-fix and approval facts that only git answers.
  After a repository's first run, it reads pull request facts from the event store alone.

- The role-lease core (`rolelease`, with its fakes `rolelease/leasetest`) holds the strict codec of every key kind of the role lease buckets and the pure decisions over them: claims, receipts and expiry, admissions, activation, the generation move, recovery and succession.
  It imports no NATS client and makes no NATS call: the role service runs its decisions on real storage, and Dispatch and the daemon read leases through `rolelease.Reader` over a transport each of them supplies.
  Every decision runs on the package's fakes, which serve stale reads, lose answers and refuse writes at a full store, and the one-holder model's traces (`tests/models/role-epoch/`) drive the same decisions in its Go replay.
  A decision refuses evidence that is about something else, older than what it must show, or not known to be complete: the caller hands in what it read, with its position or its end, and never a bare yes.
  A SEND admission's replay-retention horizon starts when its first conditional decision to return the stored outcome to an authorized caller commits, not at completion, settlement or physical reply.
  Retries preserve that horizon, and purge waits for both the horizon and settlement; missing answer-time evidence prevents purge, including for never-answered background-completed records.
  A send's expiry, loss or recipient refusal is decided once, and its SEND record keeps that decision with what the sender's notice prints of the message, so a recovery finishes the decision after the lease or the stored copy is lost.
  A stored marker, dead letter or sender notice that is no older than the send names its decision; a handled position or a floor alone names none, since either can cover the other kind.
  A decision that still owes a write stays owed in its record: every read of its copy takes the copy as decided, and it takes the project's one pending slot only behind the earlier undecided copies.
  A send's answer is selected once, before its copy is published, and its record and its copy's wrapper keep it with the holder and epoch pair observed then; no retry, move or recovery selects it again or takes the pair from the current lease.
  A send to a role that has no lease finishes in its own record: the record owes the loss's marker and notice, and an executed action's answer does not make it a canonical send, which only a move does.
  A listing names the filters that it was asked for and the last sequence that the bucket's leader held then, since only a listing that reached that sequence shows that a key it lacks is absent.
  The old claim names no live-push context, so a first move's lease states that its holder's context is unknown, and nothing is pushed to a native subject for it until the holder claims again.

- A holder's suspend mark reaches the decisions as evidence that the role service qualifies; the core checks only that it names the holder and that its basis suffices, and what does not suffice grants, removes and refuses nothing.
  The storage adapter's fence-free leader absence proof serves only missed owner-wake recovery: it clears older wake debt, never none-waits answers or role-taking decisions.
  Owed none-waits answers retire silently on confirmed absence only behind the ordinary reader's standing marks fence; a concurrently learned mark retains its new debt.
  The role service qualifies marks against the marks bucket's actual identity and ended reconciliation generation; the fan-out identity in the reconciliation record is diagnostic for this reader.
  Startup discovers held and marked sessions; later discovery walks mark-record sequences so rewriting an existing key is not hidden by an unchanged subject list.
  Marks-durable deliveries schedule fresh reads rather than supplying decision evidence, and the service's wake key belongs to the role lease bucket, not the fan-out bucket.
  A replaced marks history preserves owed decisions but discards the old history's observation minima and mark bindings; delayed work carries its history token, so it cannot reintroduce them.

- Each marker-collection pass obtains its age sample from an acknowledged conditional checkpoint write against fresh leader-observed stream history and bounds.
  The core selects the starting frontier; the runtime owns age samples, cancellation and purging.
  Role-gap constructors return templates; the runtime supplies a fresh leader-observed subject predecessor immediately before storage.
  The core binds the store condition and both predecessor headers together without changing the template or stable identity.
  A duplicate acknowledgement still requires authoritative readback of the stored marker, whose original predecessor remains unchanged.

- A send's record in that core outlives the message: it is what a retry is answered from and what a recovery finishes.
  A send's answer is selected once, before its copy is published, and its record and its copy's wrapper keep it with the holder and epoch pair observed then; no retry, move or recovery selects it again or takes the pair from the current lease.
  A SEND admission's replay-retention horizon starts when its first conditional decision to return the stored outcome to an authorized caller commits, not at completion, settlement or physical reply.
  Retries preserve that horizon, and purge waits for both the horizon and settlement; missing answer-time evidence prevents purge, including for never-answered background-completed records.
  An imported record and a record rebuilt from a mailbox copy count as answered from the committed end of their move or recovery, so their horizons end even when no sender asks again.
  A move carries every record that is open, owes a write or never had a first answer, so an earlier generation answers only from a record whose horizon still runs, and where none counts the id is new.
  A send's expiry, loss or recipient refusal is decided once, and its SEND record keeps that decision with what the sender's notice prints of the message, so a recovery finishes the decision after the lease or the stored copy is lost.
  A stored marker, dead letter or sender notice that is no older than the send names its decision; a handled position or a floor alone names none, since either can cover the other kind.
  A decision that still owes a write stays owed in its record: every read of its copy takes the copy as decided, and it takes the project's one pending slot only behind the earlier undecided copies.
  A send to a role that has no lease finishes in its own record: the record owes the loss's marker and notice, and an executed action's answer does not make it a canonical send, which only a move does.
  A keep-again send that joins an imported message gets a record of its own that refers to the message's import group, owner and copy coordinate, but owns no copy: it answers what the owner answers now, so a loss after the join reaches it too.
  A purge, move or import that removes or leaves behind the owner writes the owner's final outcome into the group in the same batch.
  A committed group outlives every bound record that refers to it, since nothing else can answer once its owner is gone.

- A role's move off the old path, and its recovery after a loss, are decisions of the same core.
  A move writes its imports before it commits, each stage under the move's activation id, and nothing reads a stage as mail or as an answer until the lease of that activation is Active: an aborted move leaves no authority, and the next move removes the copies that it does not take.
  NATS takes at most 1,000 messages in one atomic batch, and a role can have more unread messages than that: a move's commit writes only the stages that owe a report and relies on the lease's revision for the others, and a disposal or a drain deletes in slices that its caller repeats.
  A move stores its decision on each open legacy action in a stage key (`kdec`) before it commits, and the first application after the commit deletes that key in its own batch, so a crash cannot change a decision and a late repeat cannot close a retry that replaced the action.
  A move and a legacy admission share one condition: a prepare closes the role's CONTROL head, and each legacy admission writes that head again at the revision it read, so no action appears behind the list that the commit checks.
  A send counts as new only on a lookup that follows a read of its role's Active lease, and its admission depends on that lease's revision, so a send whose message a move or a recovery imported cannot be stored a second time; the price is that concurrent sends to one role look up again.
  A mailbox copy and its keys live in two streams that no batch joins, so a disposal first claims the copy's index key and only then deletes the copy: a claimed copy is never imported, and an imported one is never claimed.
  Each committed activation stores one commit mark on the role's fence subject before it retires an original, so a recovery that finds the role without a lease can still tell that there was one.

- A start that finds the lease bucket or the mailbox stream lost or replaced moves every lease into a new generation, and the recovery in that move decides what the loss left open.
  A generation counts positions in two streams, so its `stamp` names the identity of the lease bucket and of the mailbox stream as the move read them at its start: a start that finds another identity under its own generation gives that generation up and moves to the next, and a helper copies nothing more into it.
  Replicas that join one long move write the same first stamp again, so each later stamp write rests on a read made directly before it and on the value that must still stand there, never on the revision of the helper's own earlier write: otherwise they would undo each other without end.
  A recovery counts as one that can have lost records unless the streams' own identities show otherwise: the generation before it is complete, the lease bucket still has the identity that its complete key names, and the mailbox stream has another one than that key names, with the recovery record of it.
  Each of its helpers takes the same result, which can turn to a possible loss when the bucket is lost again, and never back.
  A recovery that can have lost acknowledged writes trusts no lease alone: it takes its own fence and reads the role's old lanes with a first move's scan, behind a guard where the role has no lease, and only a commit mark or evidence that a leased role alone makes gives the role its lease back.
  Without that proof the old path keeps the role, and a staged copy whose past nobody can tell owes its sender one loss notice.
  The guard, the pending import and the lease name the recovery that wrote them, and only that name shows whose work it is: an activation id, a fence message or an absent key shows nothing of who made it.
  A recovery's decision that a role keeps no lease stays in the role's guard until the generation's complete key is written, and the serving stamp waits until every such guard is gone.
  Two helpers can run one recovery, and one can go on with an old scan after the other finished: each lease-bucket write of a recovery, the serving stamp among them, is conditioned on the `moving` stamp as the helper found it before its first read, so a helper that another one overtook writes nothing.
  The mailbox stream refuses a message id for its whole duplicate window, also once the copy under it is deleted, so an imported copy's id names the activation that first stored it, and another activation can store the message again.
  That activation proves no commit, and a message can have several imported copies: only the one that a committed import's record names is mail, and a read, a receipt, an expiry and compaction pass over the others.
  A lost bucket takes with it the claim that keeps a late delete off a copy, so an import takes a stored copy only under its own activation id or from a stage of its own generation, and otherwise stores its own.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres, but for the answers its GitHub clients keep for their conditional reads (`githubapp.ConditionalReads`), which a restart rebuilds from GitHub, one full read of each URL.
  A GitHub 304 updates the stored answer's metadata and validator only when its own ETag selects that response under RFC 9111 §4.3.4 and that exact answer remains cached, so an unmatched or late validation cannot replace a newer answer or restore one the byte bound evicted.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  One exception is `receivingBodies` (`internal/dispatch/api/request_key_received.go`), state a later request reads from one process's memory alone: the count of each keyed request body that process is reading, which `GET /api/v2/request-keys/{key}/received` answers to the caller the key belongs to.
  It is safe there because only the process reading a body can answer how much of it has arrived, no request needs that answer, and every other process answers 404, which tells a client nothing, so the client keeps the silence bound it had.
  A process also keeps its boot's keyword ranking in memory, so two processes can rank differently during a move to BM25.
  Each process reads the database's state again at boot, so a restart loses no state another request needs.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and every process runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked, and a schema change made outside Dispatch's migrations to a counted table (a child table attached, a column swapped) or to a function the count calls marks nothing either: after either, the operator inserts `('everything', '')` into `backlink_pending`.
  A migration that changes a counted table's inheritance or columns, or a function the count calls, inserts that row in its last statement.

- An index no statement reads any longer is dropped by the store, in the release after the one that stopped reading it and only once every process of an earlier build has ended (`internal/dispatch/store/README.md`, "Retired indexes").
  Each process drops it concurrently in the background once it serves, never in a migration, since a drop waits for every transaction on its table and for the maintenance that holds it.
  A rebuild of the database's indexes must read the store's retired-index list and rebuild no index on it.

- Only required migrations gate readiness.
  Deferred index builds run after the server starts serving, without holding the advisory lock another server needs to prepare its schema.
  The installed one-machine lifecycle opts into refusing recorded migrations that its image does not cover, under the runner's existing migration keys and before effects.
  Its final compatibility read and readiness opening share the migration key; registration and asset waits finish before that short critical section.
  Ordinary rolling releases retain their existing unknown-version policy, and the installed check does not freeze the schema once serving starts.

- Restricted project classification and the privacy-state API use one preparation-aware database query.
  Missing, preparing and private projects give the classifier the same non-public result, while a failed read remains unavailable.
  Only the configured issuer and subject, or an explicitly enabled issuer's verified stable STS role, may use the dedicated route.
  Optional Unix classification and issuer-discovery listeners preserve the logical HTTP origins and normal token verification without publishing another TCP port or granting authority from filesystem access.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- A Legion launch has one initial report receipt.
  A correction names its returned predecessor and has its own receipt.
  Repeating either submission returns that receipt, even after it was returned or an HTTP request key expired.
  An issue's transaction orders launch retirement and report acceptance; cancellation after acceptance keeps the receipt without allowing it to advance work.
  A proven worker session may submit its bound report while its daemon is unavailable.
  Accepting a report does not approve or certify its work; an older daemon and plugin keep using the legacy handoff and step records.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- The listener and Dispatch share `internal/mergestate`, the merge-state reads owed to pull requests with a subscribed session, kept in the `envoy_merge_state` bucket, which has no expiry.
  A push to such a pull request's head or base, a new subscription and the listener's store becoming ready owe a read; Dispatch's reader reads GitHub through the configured App client, and the listener stores each confirmed conflict once for each head on each subscribed session's own consumer.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- An answering search transaction resolves its current viewer and every row-derived ranking input together, so a gate read or losing hedge cannot lend another snapshot's hidden issue order to its answer.
  Historical candidate bounds apply the item's owner rule before limiting rows; a stored keyword version's project label does not establish ownership of a conversation file.

- The store decides at each boot how keyword search ranks, from the database alone: BM25 where the database holds the extension `pg_textsearch`, PostgreSQL's built-in text search where it does not.
  No setting chooses, since a setting could contradict the database.
  It reads whether the server loads the library from `pg_textsearch.library_version`, because a login with no special rights cannot read `shared_preload_libraries`, and an unloaded server still accepts the extension's other settings.
  A run of migrations decides under the migration lock.
  A server that leaves its migrations to `envoy-dispatch migrate` decides again at its boot without that lock, which the next release's run can hold for a whole index build; that boot is the only one that sees a library gained or lost between two releases.
  The store creates the extension itself, since a recorded migration never runs again, and leaves the statement out of the landed files in memory, so the files keep their checksums.
  In the same way it lets a login that may not update the extension `vector` pass the one migration that updates it, since every query runs on the older version.
  A database that holds the extension on a server that lost its library is refused before any migration: every read and write of a table with a `bm25` index fails there.
  A boot that takes the built-in ranking records it in `search_builtin_ranking`, and only that record starts a move, in which a process answers from the built-in read until every search index is built.
  Without the record, a database that has always ranked with BM25 would leave it for a whole index build whenever one index was missing.
  Both rankings read one table, `search_items`, and differ in one statement, so a move copies no data; what follows the candidate read does not know which ranking ran.

- A table derived from other rows is kept from a change source that already carries each change - an owed table its writers' triggers fill in their own transactions, a NOTIFY, a cursor - by a loop that source wakes, which also runs a pass at boot and after each LISTEN of the process's listener hub, since Postgres replays no notification sent while nothing listened.
  Each such loop's wake is registered on that hub in `cmd/dispatch`'s `configureWakes`, before the hub runs, and passed to the loop, so the wiring of every loop is in one place and a test hands a loop wakes of its own.
  A timer stays only to check liveness at constant cost, never to rescan or rebuild what a change source can name.

- A check's `ci_check` names an individual CI job, not a merge gate such as `merge-bot` or `merge-window` (`INVALID_CI_CHECK`).
  Dispatch accepts an agent result only at the repository and commit where it verified that the job had no runs or only skipped runs.
  The whole-suite job named `ci` provides repository CI evidence, not evidence for an individual check; a map entry cannot give it authority over that check.
  A counted run takes precedence at that repository and commit, even if it arrives after the agent's result.
  Expiry of the listener record does not restore a superseded result.
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since ci-ok is a roll-up of every job and a check names the job or target that proves it, and the ci-ok runs from before then still decide a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`): the one selection of a check's runs holds the rule for the results read, the check states settler and the merge gate alike (`internal/dispatch/cichecks`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces; a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses; the listener records the statuses its App's webhook delivers, the terminal ones, onto the records it holds of their commit, since a status names no pull request, and with `ENVOY_GITHUB_CI_COPIES=on` it publishes those statuses' copies.
  A commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- A results read discovers whole-read requests before persisting them in one conditional batch.
  Close preflight uses that discovery without flushing on the pool; it persists a nonempty batch in a short transaction outside the close action's commit hooks, so a refused close stores the refresh without committing its Idempotency-Key.
  Dry-run, read-only and at-cut reads add no refresh writes.

- Dispatch's CI intake writes a Postgres CI record from the listener's copies of GitHub's CI deliveries on `ENVOY_CI_COPIES`, its receipt of each copy on `ENVOY_CI_RECEIPTS` and the repair's answers on the GitHub lane, through the durables `dispatch-ci`, `dispatch-ci-receipts` and `dispatch-ci-notifications`.
  The intake binds the `dispatch-ci` and `dispatch-ci-receipts` the topology declares and creates `dispatch-ci-notifications` itself; it deletes and changes none of them, because deleting a consumer of an interest-retention stream can remove its unread messages.
  Only the intake writes the CI record: the repair (`internal/dispatch/cievents/repair.go`, run by the delivery reconcile's pass) reads from GitHub the one object a later event proves owed and publishes GitHub's answer on the lane for the intake to apply, so a repair and a delivery of one object are ordered by the record's one rule, never by which arrives first.
  A completed job failure can reach the daemon before the suite settles, including a whole-suite job a check's map names.
  `check.state_changed` carries that failure as evidence without making it the check's verdict.
  A plan, step or role-holder change can change whether an absent-job result counts.
  Its write marks the issue that owns the check for publication and the merge window in the same transaction.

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

- The topology command and auth service share the canonical grant lifetime, and topology's retirement interval also reads the canonical server-clock skew allowance.
  Before adding a protected capture, ordinary provisioning waits that interval from the command's start, first install included, closes its connection for the wait, then signs in and validates admission again.
  No capture added means no wait; admission history and server restart times supply no shortcut.
  Only `apply` waits; the read-only deny check does not.

- `infra/aws-provider/` builds a corrected Pulumi AWS plugin from pinned upstream sources.
  `.github/workflows/release-envoy-infra.yaml` publishes its platform archives and corresponding source under a release tag of their own, with checksums and provenance.
  The consumer's explicit AWS provider selects that plugin's version and download URL; the component only inherits the provider and refuses any other version.

- The bootstrap of `aws:Dispatch` runs as the server's master login, and inside a database that Dispatch's login owns.
  It resolves names in `pg_catalog` alone and names the schema `public` for each extension, because a function that another login made in `public` would otherwise run as the master.
  It runs before the service, the backup and the restore change, so a failed upgrade that left the server below PostgreSQL 17 stops the update while each task still fits that server.

- `infra/eventstore` renders Legion's event store with no cloud's types: the ClickHouse server's files, its logins, the Keeper ensemble's file of a store of several replicas, the backup job's script and login, and the bus reader's configuration and environment.
  Each cloud's component turns them into that cloud's resources, so every cloud's store runs the same files, and the reader runs the configuration Legion's store tests run (`internal/dispatch/telemetry`).

## Invariants

- The Envoy image (`docker/Dockerfile`) also builds `envoy-infra`, so a Kubernetes Job runs `envoy-infra buckets create` from the image a deployment already pins.
  Its build stage holds no copy of the root `go.work`, so it makes a workspace of this module and the Envoy module in `infra` alone, and the image's other binaries build from `packages/envoy/go.mod`.
  It bundles the session's standalone role example from `envoy-client` into a static Bun asset of the same release; the operator copies it out without giving the session access to Docker.

- A session reads every message through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took: add no plain NATS subscription and no fallback.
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

- A role's holder generation lives in one copy outside NATS, the generation authority (`rolegeneration`), which a recovery raises before the role service serves again.
  A backend interface holds the copy, and the address's scheme picks the backend: a Cloud Storage object (`gs://`) in production, and a Postgres database (`postgres://`) on the one-machine setup and the AWS components, whose provisioning job makes its tables and whose role service's database user may only read them, insert a version and move the pointer.
  Each version has a token and a creation time that the store sets, and a token never repeats, not when bytes repeat and not after a delete, so every update, a compare-and-set on the token read, lands only on the copy it was decided from.
  `Advance` and `CreateAt` are written once, over the interface, and every backend and fake passes one conformance suite (`rolegeneration/authoritytest`).
  The package imports neither NATS nor Pulumi, so a recovery runs it, through `envoy-infra roles generation`, with neither the store nor the role service up.

- The identity command (`cmd/envoy-identity`) signs identity tokens, and the auth service (`envoy-broker`) only verifies them: no binary does both.
  A signer inside the verifier's binary would be a second way to trust a caller, which a missing setting could turn on in production.
  So the signing code lives under `cmd/envoy-identity/internal`, which no other binary can import.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.

- The listener derives key-based storage ids and delivery-record keys through `bus.MsgIDKey`.
  For a publisher-owned key and for the daemon's `legion-` family, the base is the dedupe key itself, followed by a content digest for a daemon outbox key; for every other key it is `envoy.caller.` followed by the key, a prefix no publisher writes.
  `ENVOY_LEGION_KEY_POLICY` stages who may publish under that family: one decision allows only the daemon's own broker token, `observe` (the default) records it on the request record line and changes no outcome, and `enforce` refuses every other caller with a retryable `403`.
  That refusal is a plain `APIError` naming `dedupe_key`, neither a capability refusal nor a publish-denied text, because the daemon's outbox finishes a row on those two and retries it under the same key on any other refusal.
  Enforcement follows evidence from real traffic that every deployed daemon's credential is allowed, because a refused notice waits in the daemon's outbox until the listener accepts it.
  A takeover copy and its withdrawal mark instead share an id containing the original frame's stream sequence, which remains readable across listener releases.
  Caller-supplied envelope keys do not change; the listener's takeover copy of a Dispatch `publish.` message uses `publish.takeover.<hex>` so a caller's earlier minted key cannot suppress it at the host.

- A topic is compared only through `contracts.TopicForms`: issue, agent and role subjects have an old and a project form.

- The envelope, the shared constants, the Dispatch tool specs and the block schema are generated from `packages/contracts`.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` does, which every Go client of the listener's `/v1` API uses.

- A role dead letter is built only by `internal/rolenotice`, which imports `internal/contracts` alone, so it links no NATS.
  It bounds every letter's encoded body (`MaxBody`) and is the one decoder of a sender notice, so a reader takes the bound from it and keeps no copy of the rule.
  Every producer of a role dead letter imports it and renders no letter of its own.

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, receipt answers, the role lease read, the role service's read, send, execute, completion and chain contracts, and the records of a session's mark) and imports the standard library alone.
  `presence` writes and reads presence records, and `positions` writes session positions, by a publish to the key's subject on a NATS connection and a read of its acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.

- `attributiontext` owns the public pull-request attribution inputs that Dispatch reads.
  The webhook normalizer and that package use one parser, `internal/prtext`, which imports the standard library alone so intake links no Dispatch implementation.
  The public package defines its own input type and converts it by value at the parser boundary.
  The parser version binds a body's carried inputs to the rules that read them; a reader accepts no inputs from another version.

- Bazel's Go analysis checks Dispatch’s imports of Envoy internals and selections of raw bus handles in each production package.
  An existing exception names the exact import or member and its issue in a `//envoyboundary:allow` directive above that file’s `package` declaration.
  It does not exempt other imports or members in the file.
  Module notes separately govern imports between Dispatch packages; `cmd/dispatch-modules/baseline.txt` records existing exceptions to that order.
  Run `go run ./cmd/dispatch-modules write` after a change that can change its outputs: it writes the markers under `internal/dispatch/tables/lint-packages/` and sorts the baseline.
  Run `check --exact` to compare markers and the baseline with `write`'s output; the plain check allows a build constraint to change which files are active.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

- With no layout step, the hub's render and Cipher's placement are the single-account ones: the render declares no account and carries no step tag, and every client but the hold census's user sits in the account `BROKER_NATS_ACCOUNT` names.

- Only the hold census's grant names a `$SYS` subject, and only its user, `hold-census`, sits in `$SYS`, admitted only while the writer hold is held.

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

- Catch-up, fan-out and the role service each serve only while `bus.HubGate` passes the build of the server each of their connections is on against `natsversion`'s hub rule, which names the nats-server builds that carry the fix of nats-server's `LoadLastSeq` fault and the services it checks ahead of a minimum; until that rule names a build, it passes every hub.
  nats.go keeps no `git_commit`, so the bus's dialer keeps the first INFO line of every socket it dials, and a connection the bus did not dial cannot be checked.
  The rule lives in `natsversion`, a root package, so the daemon's module can read it too.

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

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; `infra/README.md` deploys it with Pulumi.

- A restore of the role bucket `envoy_roles` runs `envoy-listener raise-holder-epochs` after the restore and before any listener serves the restored store, so no epoch answered before the restore is answered again.

- `infra/frontdoor-tailscale/` builds the image of Dispatch's tailnet front door, and `.github/workflows/frontdoor-tailscale-image.yaml` pushes `ghcr.io/cybermonklabs/legion/frontdoor-tailscale` from main, which a `gcp:Dispatch` deployment pins as `tailscaleImage`.
  It is upstream's Tailscale image with only tailscaled rebuilt, by upstream's own Go, from upstream's source plus one patch.
  Upstream's Serve proxy asks the app for gzip on behalf of a client that sent no `Accept-Encoding` and decodes the answer under the gzip `ETag`; the patch passes the client's `Accept-Encoding`, and the app's coding and validators, through unchanged.
  A move back to upstream's image breaks each conditional read of an answer with a strong `ETag` through the front door.

## Where to start

- `docs/architecture.md`, then `cmd/listener/main.go`.

- `cmd/dispatch/main.go` and `internal/dispatch/api/routes_table.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `envoy-intake.md`, `mcp-bridge.md` and `contracts.md` describe the listener, the webhook intake receiver, the MCP bridge and the contracts.

- `envoy-infra.md`: the Pulumi components of `infra/` and the `envoy-infra` command.

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
