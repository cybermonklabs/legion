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

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views and writes counts from a replay of the default branch, not its patches.

- `event-jobs git-facts`, in the same binary, also runs apart from the servers: it fetches each listed repository's default branch and pull request heads into a clone that its runs keep, and writes the merge, conflict, review-fix and approval facts that only git answers.
  After a repository's first run, it reads pull request facts from the event store alone.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).
  HTTP application assembly owns the router and the dashboard assets it mounts, alongside the startup and release code that uses them.
  Platform owns reusable routing primitives, not the application assembly or its domain dependencies.

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres, but for the answers its GitHub clients keep for their conditional reads (`githubapp.ConditionalReads`), which a restart rebuilds from GitHub, one full read of each URL.
  A GitHub 304 updates the stored answer's metadata and validator only when its own ETag selects that response under RFC 9111 §4.3.4 and that exact answer remains cached, so an unmatched or late validation cannot replace a newer answer or restore one the byte bound evicted.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  Its storage identity includes the retained comment and owner-scope captures, so missing capture storage or a disabled capture trigger also prevents reuse.
  One exception is `receivingBodies` (`internal/dispatch/api/request_key_received.go`), state a later request reads from one process's memory alone: the count of each keyed request body that process is reading, which `GET /api/v2/request-keys/{key}/received` answers to the caller the key belongs to.
  It is safe there because only the process reading a body can answer how much of it has arrived, no request needs that answer, and every other process answers 404, which tells a client nothing, so the client keeps the silence bound it had.
  A process also keeps its boot's keyword ranking in memory, so two processes can rank differently during a move to BM25.
  Each process reads the database's state again at boot, so a restart loses no state another request needs.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and every process runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked, and a schema change made outside Dispatch's migrations to a counted table (a child table attached, a column swapped) or to a function the count calls marks nothing either: after either, the operator inserts `('everything', '')` into `backlink_pending`.
  A migration that changes a counted table's inheritance or columns, or a function the count calls, inserts that row in its last statement.
  Such a migration also moves `keptCountManifest` (`internal/dispatch/refs/kept_counts.go`) to the migrated database's value: under any other value the worker trusts no count and stores none, so every read counts live.

- An index no statement reads any longer is dropped by the store, in the release after the one that stopped reading it and only once every process of an earlier build has ended (`internal/dispatch/store/README.md`, "Retired indexes").
  Each process drops it concurrently in the background once it serves, never in a migration, since a drop waits for every transaction on its table and for the maintenance that holds it.
  A rebuild of the database's indexes must read the store's retired-index list and rebuild no index on it.

- Only required migrations gate readiness.
  Deferred index builds run after the server starts serving, without holding the advisory lock another server needs to prepare its schema.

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

- One list, `store.RowSecurityClasses` (`internal/dispatch/store/row_security_classes.go`), says of every table, partition and view of Dispatch whose rows it holds, and which row gives each of its rows a project or an owner.
  The fill of stored rows' keys (`store.FillKeys`) and the copy of a moved key to the rows below it (`store.CopyKeys`) are made from that list, so a table states where its project comes from once.
  Key fills split a crowded heap block into smaller row spans under the transaction's bound; a process restart repeats the unfinished block.
  A migration that makes a relation adds its entry, and `TestEveryTableIsClassedForRowSecurity` fails on a relation of the migrated catalog that has none.
  Retained comment marks and queued search vectors keep captured source protection after deletion; document revisions require recorded removal before they can become deployment-owned.
  A retained search row without captured provenance keeps its earlier stored protection on an update, stays incomplete and cannot use null keys to admit a request reader.
  Each fixed schema migration renders from the canonical registry at its installation stage, so later surface activation cannot add references to columns that do not exist yet.
  A later migration that replaces shared propagation functions preserves every earlier installed child and copied-source restriction.
  Activating message reader restrictions replaces the kept-count invalidation watchers in the same migration, so a warm scalar cannot outlive its source restriction.
  Copied-source refreshes and retained-source fills take canonical item owners before item rows and reread owner provenance after acquisition.
  A caller that already holds item rows supplies its earlier owner set instead of acquiring another advisory owner, so source repair cannot reverse the writer lock order.
  A key fill commits its progress with each batch, while the server holds the fill's process-wide lease.
  A bounded fill names its items before it waits and reads their owners again once it holds them; a changed owner ends the batch, and the caller tries again.

- An agent session belongs to the project of the first credential held to one that used it, and `agent_sessions` keeps that project for good.
  A limited member's personal token can place an unplaced session only while that person alone has used it.
  The report of an edge listener only hides a session, because an edge stands at a public address, and whoever breaks into it can report any session with any credential.
  It adds its projects to those that a reader of the transcript must see, and it ends another sole person.
  A session with no row gets one in the project that the edge names, marked `placed_by_edge`, so that an honest outside agent is hidden from its first report.
  The first use by a broker's credential that no edge reports proves the session, takes the mark away and decides the row as a first use does; a use that only names the session proves nothing.
  Until then nobody reads the transcript while a project is private.
  A message to the session is refused while anything is restricted, like one whose receiving registration cannot be read, because a message takes its project when it is stored.
  Dispatch never answers an edge's report as settled, because the listener in the cluster where the same credential registers would then not send the report that proves the session.
  An operator can end the mark of a session that never gets a broker's credential (`docs/site/src/content/docs/dispatch/server/project-ownership.md`).
  Dispatch attempts to record a proven or writer-named credential's use before the request writes content.
  A failed record refuses the request unless authoritative status shows only public projects and full members; that case logs the failure and retries on a later request.
  A session-owner tie first waits at most 200 milliseconds for a lock; only that limit permits an uncached public request to continue without the tie, while other tie failures keep their existing refusal.
  A restricted or unread deployment retries under the API's five-second transaction bound and returns a retryable refusal at that bound.
  Each session-use transaction also has a PostgreSQL transaction limit of at most five seconds, preserving a stricter active limit, so a hung caller cannot retain its first-use lock indefinitely.
  Listener registration and claims that hold or replace a registration store the receiving credential and report its use independently, without delaying or refusing the operation for the report; a non-broker claim on an existing own registration keeps the registration's scope and credential unchanged and reports no use.
  A failed report leaves the use unsettled, so a later registration or claim that stores a credential reports it again.
  Changes to the recorded person or held-project facts announce `events.SessionAccessChannel` in that transaction.
  Stream readers must see every recorded held project, and a limited reader must also be the session's sole recorded person.
  Registration reports neither fence direct-NATS producers nor reconstruct unreported uses.
  A session's recorded person becomes a stored reader only after a history-completeness boundary covers that session and no earlier use is known.
  Before transcript visibility switches to `agent_sessions`, migrations copy the earlier recorded project restrictions into its cumulative targets and mark older sessions.
  A record of a session's use never changes the session-owner ties that address deliveries.

- Every request's SQL runs through the request pool as `dispatch_app` (`NOBYPASSRLS`, non-owner, `NOLOGIN`) inside a transaction that sets the caller's viewer (`internal/dispatch/store/viewer.go`), and the server's own background work, migrations and viewer resolution run through `Deps.System` as the tables' owner.
  A request that must read or write past row security uses `store.AsOwner`, `store.AsOwnerIn` or `store.QueueAsOwner` under an `OwnerRule` that its route declares (`OwnerRules`), and any undeclared rule is refused at run time.
  Deferred write-batch statements retain the execution role of the declared operation that queued them, and restore the request role before later request statements.
  Every view in schema `public` sets `security_invoker = on`, and every owner-run function pins `search_path = pg_catalog, public, pg_temp` and revokes `EXECUTE` from `PUBLIC`.
  Independent repeatable-read transport snapshots must resolve authoritative grants within that snapshot, restore `dispatch_app` and replace all five transaction-local viewer settings before protected reads.
  No write-only listed-project hold may widen those reads.
  A visibility check of the live transports, the delivery recipients or the keyed answers that finds no viewer in its context answers an error.
  A check that let everything through instead would show what it is there to hide, and nobody would notice.
  The system-work mark is no viewer: live subscriptions run under it, so the server's own read names `model.ServerViewer`.
  A count of references applies the tests of both ends that the list of edges applies, also to a block whose item stays visible.
  No request can find what it may not see by taking away the rows of a table whose row security already hides them, so each read tests that a node is visible, not that no hidden node is there.
  The committed empty answer of a document's removal can be replayed after its row is gone, to the same caller, key, method and path alone, under the answer's stored protection and the caller's present access; the replay claims no key and runs no write.

- Background rewrites and recovered definitions build model context through the request pool, even though their leases and completion writes are server work.
  While access is restricted, the context admits only the project of the subject's issue, or else of its document, with no person or session exception; a subject with no project fails before the model call.
  Reader vocabulary is limited to that project before aggregation; unplaced vocabulary is omitted.
  A definition's first attempt retains the caller's own access, and all-public background context retains the system reader.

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

- `issue_last_event`, each issue's newest event id, is written by the statement triggers on `events`, the event append's upsert and the release pass `issue-last-event-fill` alone (`internal/dispatch/store/README.md`); `changed_after=` reads it, and no column of `issues` carries it, so the append's update of `issues` stays heap-only.
  `issue_folds`, each issue's key and title folded as the Board's `q=` matches them, and `issues_never_appended`, the issues at `last_seq` 0, are written by `ENABLE ALWAYS` row triggers on `issues` alone, in the writing transaction, and each is filled by its migration in one transaction with its triggers; the append, which writes `last_seq` from one value above 0 to another, runs neither trigger's function.

- An issue's key is its project's key, a hyphen and its number: the create path makes it at the insert from the project's key and its `next_number`, and no server write changes an existing issue's `key` or `project_key`; a project's key holds no hyphen (`contracts.ProjectKeyPattern`).
  The trigger `issues_key_has_project_prefix` guards it in the database: an update of either column of `issues` that leaves a key outside its project's key fails with `check_violation`, whatever the statement's form.
  The `issuecolumns` analyzer (`internal/lint/issuecolumns`) refuses a non-test write it reads that sets either column, in SQL or through the PATCH's column builder (`set`).
  The `/api/v2` list's `roots=`, its cut of inherited `advances` (`v2_cut_roots`) and the index `issues_cross_parents` read a parent's project from its key and read no parent row, so each rests on that invariant.

- The `/api/v2` issue list holds its reader's access rule: no row names or counts an issue its reader may not read, and a walk up or down a chain stops at the first such issue.
  A row's inherited priority is the exception: `resolved_priority` and `priority=` read its whole parent chain for every reader, as the issue read does, and `priority_from` is null where the reader may not read the project of the issue it names.
  `/api/v1` does not hold that rule.

- A table derived from other rows is kept in one of two ways.
  Row or statement triggers on the rows it derives from write it in the writing transaction.
  Otherwise it is kept from a change source that already carries each change - an owed table its writers' triggers fill in their own transactions, a NOTIFY, a cursor - by a loop that source wakes, which also runs a pass at boot and after each LISTEN of the process's listener hub, since Postgres replays no notification sent while nothing listened.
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
  A delivery is judged by the receiving registration's authenticated credential, not by a session's authors or its earlier project use.
  The outbox and listener read the stored item's canonical protection again at their final send boundaries; an unread verdict keeps the durable delivery pending.
  The application gives the outbox its access checks as callbacks, so the outbox imports no project policy.
  Dispatch's own refusal, to the credential that still holds the registration, ends an event on a topic that the session follows: the listener acknowledges it and counts it as `recipient_refused`.
  A refused item on the session's own subject, and a copy that waits for a role, is given back, because the access or the holder can change before it expires.
  The verdict on an item that a cluster listener asks about carries the event's payload and summary as its receiver may read them where Dispatch's one event projection changes them, and the listener writes them into that session's frame alone.
  That verdict also says where the envelope's `in_reply_to` leaves that frame, which is where the projected payload does not name the item that it answers.
  The rest of the envelope follows the projected content: the listener asks no second question about a session that a field names.
  An edge listener gets a verdict and no content, because its server stands at a public address and Dispatch cannot check the credential that a question names.
  It asks on a subject of its own and reads the answer at an address of its own; its NATS grant alone holds both, and Dispatch knows from the subject that an edge asks, never from what the request says.
  It asks about the event as its own projection leaves it, without the followers, writers and references that the session may not see.
  Where Dispatch's projection would still change that event the verdict is no, and the edge listener ends the event, counts it as `recipient_part_hidden` and logs its id and type.
  A projection that fails, or that has no receiver to project for, is an unread verdict.
  Dispatch's announcement of the build it serves has no stored item to judge and names no project, so it passes without a verdict.
  A role's kept copy stays private until a current eligible holder can take it.
  A hand-over of an item to a stopped agent's Legion daemon is a delivery as well, because the daemon answers from that agent's conversation: Dispatch judges it for the project of the agent's registry entry, and judges whether the writer of a post may see that agent.
  Dispatch judges a post's stored writer before it asks the listener: a session, or the project of a role's name, that the writer may not see is answered as one that does not exist.
  A message to a session that nobody knows waits on that session's subject, except from a limited member, who does not see such a session.
  For a session that the writer may not see, Dispatch publishes an envelope without the text on `bus.UnseenSessionSubject`, which no consumer reads, so both messages read as queued and a second try gets the stream's own duplicate answer.
  An answer keeps each session that its text names as typed.
  The outbox judges at each try whether the answer's writer may see a session that nothing but the text names, and an unread verdict keeps the copy pending.
  Only a session that a write names or adds as a follower can refuse the write; one that merely receives its event is judged when its copy is sent.

- A control reply of an agent checks that the caller may see the named session before it judges the requested turn, and checks the recipient's access again after the producer answers.
  An admitted stop records its withdrawals before that last check, even if the caller disconnects or loses access.

- Every listener reads Dispatch's stored privacy answer from the stream leader every two seconds, including edge and static-user listeners.
  A fresh `open` answer, or a never-stored answer, preserves delivery without a running Dispatch; `restricted` requires an item verdict, and unknown answers hold Dispatch items for retry.
  A transient hub failure keeps the last valid answer until 30 seconds after its read started, on either the monotonic or wall clock; a reconnection neither ends nor extends it.
  A refused read, an invalid or server-written record, and a missing answer after a stored one was seen make the answer unknown at once.
  Only Dispatch writes the answer, in its own provisioned bucket, which an older private-projects writer cannot erase.
  Every restricting write takes one transaction lock before other locks and stores `restricted` anew, and the first one waits 35 seconds before it changes the database.
  Later code that starts closing a project uses that same guard.
  An enabled restricting route must outlive the caller's request, the 30-second shutdown grace and the API's five-second transaction bound; none may end its write before the guard finishes.
  The reconcilers of several processes share that lock with each other and never with a restricting write.
  A reconciler opens the answer only under that lock, after reading its revision and the database on the lock's own connection in a new snapshot, and only over the unchanged revision.
  The reconciler never waits for the lock at startup or during a periodic check.
  Use reports and item checks retain separate bounded service capacity.

- Undelivered-role notes and their summary messages retain every source's projects, required parties and author-only readers, so a visible destination issue cannot disclose protected counts or references.
  Retries attach only verified source identities and retain protection already copied.
  An unresolved summary remains an unfilled row; bounded late-marker repair acts per message and does not prevent unrelated ordinary messages or events from being read.

- The statement that ranks a search's keyword candidates runs as the tables' owner under `OwnerReadsSearchCandidates`, because pg_textsearch scores a text only for a role that may read the column that its index covers, and no request may read `search_items`.
  It names no table but `pg_class`: each candidate, and each status comment's body (`internal/dispatch/store/row_security_status_comments.go`), comes from an owner-run function that applies the caller's policy, and it answers no score and no weight of a word.
  The count and the reads of the hits run as the request, in the same transaction.

- Dispatch sends each `controller.feed` copy only to the project's controller role.
  It publishes no copy on an owner topic, issue route or follower's subject.
  A feed waits in Dispatch's outbox for a live holder, without taking a copy on the role's expiring kept lane.
  Each project's feeds use an outbox owner key apart from its ordinary events, so a vacancy cannot hold up those events.
  A new claim wakes that project's pending feeds; the outbox's ordinary retries still run if the claim wake is missed.
  An unread takeover copy that the listener reports expired waits in Dispatch under its takeover key, not a second expiring keep.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- Dispatch runs the push sender under one renewable hold, woken by event commits and a timer.
  It records waiting asks and their deliveries together, then checks the Inbox rule again before sending to a device.
  To own a device, or to be chosen as a recipient, gives no access to an ask: the sender's `WaitingPairs` and `AskWaitsOn` callbacks apply the present Inbox and source rules.
  The final send refreshes the recipient's whole waiting projection before building its badge and waiting IDs, so revoking one ask cannot disclose it through another ask's notification.
  It also checks the device's present owner and browser-session generation.
  Waiting records inherit their ask's protection; devices and delivery queues remain server-only transport records.
  First-device enrollment records the asks already waiting on that person without sending them.
  Enrollment and the sender's comparison take the same transaction lock, so asks that begin waiting after enrollment are not mistaken for that baseline.
  The notification's data carries the waiting list and its read timestamp, so the worker can use them whether a browser delivers raw push data or a proposed notification.
  A delayed push never closes or replaces a newer notification.
  The worker silently re-shows the newer one when the tags match.

- A live socket holds the credential that admitted it, and access notices retire its viewer before the next relayed batch.
  One process-wide five-second epoch also retires viewers when a notice is lost.
  An event stream over HTTP reads each pass with its reader's present access, taken anew at each pass or once for each epoch; what a pass read under an epoch that has ended is not sent.
  Bounded rechecks end a socket rather than keep an unreadable viewer, except while nothing is restricted: then the socket keeps the viewer it has and reads again.
  The event log's shared identity and cursor reads cover the whole log, while scoped rows are read under the receiving request viewer before they leave.
  The shared event-log page and replay reads include the privacy-required condition in the same snapshot, retire the process-wide epoch on the first transition to restricted before publishing, and re-resolve each socket's viewer per page while any restriction stands.
  A document socket checks the protected document row before incoming appends and outgoing bytes, using the admission credential rather than the append's author.
  A scoped document reader checks changed content as well as access changes, since its newest writer can change the row's protection without an access-list notice.
  Sockets that can read every row share the public path without another per-batch database read.
  An event page that is read for a viewer with hidden rows is never kept, and its tag is taken of the projected bytes, since a session or an item can become hidden with no new event.
  The event of a person's own agent mark reaches them whether its session is visible, hidden or missing, so its absence never says that a session exists.
  Row security gives that event by login and knows no scopes, so each statement that reads the log for a recipient applies `ownMarksInSight` before its limit: a credential without the person scope gets the mark only on a session that it may see.
  That event is appended as the tables' owner under a declared rule, because its writer may not see the session.

- The live delivery view keeps raw settings, populations, job names and the generation's freshness verdict apart from the answers that a viewer reads.
  Jobs are matched and grouped by the raw values, and a viewer's own selection uses the projected text that they are shown.
  Encoded answers and expiry results belong to the cache keyed by viewer; a freshness frame is projected where it is written.
  The frame writer refuses an access epoch that has ended, and the path of an all-public deployment adds no read for projection.
  Readers with equal access share a view, which is read with the present access of one of them, less what the shared access does not hold.
  So what that reader has lost counts at once, and what it has gained comes to it alone, once the server has heard of the change and given it another view.
  Each change of access costs a view at most one recompute, beside the one that it falls in: the hub reads its readers again before it takes another view, and answers a frame that a socket refused from the body that it has already made for the present access.
  A refresh of access at which nothing changed costs no recompute: the hub keeps with each body the inputs that it was made from, read before the body, and one read for every view must find them the same before a body serves the present access.
  So an input whose change a view can miss belongs in that read (`deliveryInputsSQL`), as it stood before the projection left anything out.
  Nothing logs the project of a session or the issue of a check run's pull request, and the log gives an old pull request that still counts as unfetchable a time outside the view's window.
  The protection keys on the rows of pull requests, runs and jobs log nothing either; they stay out of that read only while no policy reads them.
  That read looks past row security, so a body made again that says the same keeps its bytes: no frame and no time in it tells a reader of a change that is hidden from them.
  A reader whose access cannot be read waits for its retry, and no other reader waits for it.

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
  The verifier brings `nats-server/v2/server` (`SubjectMatchesFilter`, `NewSubjectTransformStrict` and `IsValidPublishSubject`) into the plugin and `envoy-infra` alone.

- `core` also imports nats-server's `conf` to parse the one input of the deny digest, a hub's `auth.conf`.
  The digest holds each static user's name and nonempty deny set alone, the held marker riding its own pod-template annotation and the step the callout annotation, so a step or the held marker alone leaves it unchanged.
  Custom static grants stay supported: a user passes with denies that cover what its allow admits.
  The proof of effective flow-control protection after an apply is the writer hold's, never the pre-apply reads' or their digest's.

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

- A frame can carry a session id with nothing that says whose session it is, so while a project or a person is restricted, and always at an edge, the relay leaves that id only to the session it names.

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

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, receipt answers, the role service's chain request and answer, and the records of a session's mark) and imports the standard library alone.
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

- The mark stores `envoy_session_marks` and `envoy_session_ends` sit in `JETSTREAM` at the first hold and `STORE` at containment, where `CLIENTS` imports none of their API, acknowledgement, flow-control or key routes.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.
  No layout step creates either store.

- A service on the hub serves only while `bus.HubGate` passes the build of the server each of its connections is on against `natsversion`'s hub rule, which names the nats-server builds that carry the fix of nats-server's `LoadLastSeq` fault and the services it checks ahead of a minimum.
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
