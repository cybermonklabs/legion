---
title: Running more than one process
---
## Running more than one process

Two builds can serve one Postgres and one NATS during a rolling update, so a browser or command can reach either build.
A roll needs shared signing keys and compatible builds, and the same embedder settings on every server unless it is the roll that changes them ([Running more than one copy](/legion/dispatch/running-dispatch/#running-more-than-one-copy)).

**Every process's `DISPATCH_SIGNING_KEY` holds the key that the others sign with** (under `DISPATCH_DEV_SIGNIN=1`, `DISPATCH_DEV_SIGNIN_SHARED_KEY` instead).
A process refuses to start while a live process's keys do not share its own both ways.
A session cookie, or the sign-in's state cookie, minted by one process is presented to whichever process the next request reaches.
Each refresh token that this release stores is sealed under a key derived from the signing key that was current then, and any process whose `DISPATCH_SIGNING_KEY` still holds that key opens it.
Keep `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` consistent across processes, because the sign-in exchange must use the callback URL with which sign-in began.

**A release keeps the previous build working on the surfaces in [Two builds at once](#two-builds-at-once), except where that section or a stop-first migration needs the earlier build stopped.**
Cross a stop-first migration, which the store's rules call stop-the-world, only with every server of the earlier release stopped ([store upgrade rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases)).

Do not roll Dispatch back past `91be99d7ce57`; fix forward instead.
A build whose keyed layer lets an unresolved caller reach the handler can run a write without recording its key, so retrying a lost answer can write twice.
A priority change of an existing issue must take the dependency lock as well as its owner lock, because another writer can change the dependency graph while the priority write decides.

**A rollout that adds a project to `DISPATCH_PARENT_STATUS_RULE_PROJECTS` leaves a window until the last process of the previous configuration stops.**
An older build, or any build that does not list the project, can still accept writes that break the rule there after the new process repairs its trees.
The next `envoy-dispatch migrate` run, step-off start, or step-on start of a process whose roles include `worker` repairs them ([The parent status repair](#parent-status-repair)).
A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.

A model or thinking switch is a person's one-line direct message `/model <value>` or `/effort <value>`, as the live view sends.
It must be a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy.
Dispatch sends that shape with `connected_only` (`isSessionSwitch` in `api/messages.go`, enforced in `api/relay_message_intent.go`), because queuing it would change a stopped session's model at an unknown later time.

- One `worker` process publishes the events outbox at a time, and another takes over once its hold lapses or is released.
  One that is killed is replaced once its hold lapses, six seconds after its last renewal;
  one whose NATS stays down for three seconds, or whose failed sends meet a connection that does not answer a probe, or whose expiry pass finds by a probe a connection that does not answer (a probe made two seconds after the last one that answered, or as the pass ends when the pass reports a failure or ran two seconds or longer), or whose handover of a kept copy, in a scan batch or the fallback pass, fails a read or its forward and finds by a probe a connection that does not answer, with no failed send needed for either, releases the hold too.
  One that finds its hold lost releases it as well, which stops its renewal and deletes the row only while the row still names it.
  An outbox publish can repeat if its holder dies after NATS acknowledges it but before Postgres records it.
  JetStream's message-id deduplication lasts only `DeliveryDuplicateWindow`; it is not an exactly-once guarantee across crashes or ledger loss.
  A role claim's drain can run before an outbox keep reaches the lane; an edge claim starts no drain, so the copy can wait for a later handover while the holder receives newer events.
  The outbox's handover uses the drain's message id so JetStream can collapse their competing forwards.
  A failed handover read or forward needs a connection probe: a silent NATS connection can time out a read without reporting a connection change.
  An owner's topic send must precede its later session sends, other than the controller feed's, because a session following both subjects receives them in stream order.
  A stalled topic send therefore delays that owner's session copies too, and an owner with an unanswered send is left out of every other batch, but for a project's controller feed, which has a lane of its own.
  Up to four concurrent batches let unrelated owners proceed while a role forward waits for acknowledgement.
  Once every `worker` process's NATS client has reported itself disconnected for 3 seconds, a Retry answers `pending`, as a message's create does from the start of the loss; nothing is lost, and the intents go out once a `worker` process reconnects, within `model.IntentMaxRetryAge`, which must stay shorter than the stream's duplicate window.
  The log line that ends a publisher's turn carries `stopped` and `stopped_by`, which bound the moment that it stopped; the one that begins a turn (`took the publisher hold`) carries `started`, read before it published.
  Keep batch statements off the connection reserved for hold renewal, because a long statement must not make a live publisher lose its hold.

- GitHub budgets the App and each installation, not each Dispatch process, so the shared holds in `github_rate_limits` must apply across the fleet.
  GitHub may ban an integration that keeps sending requests while limited.
  An installation's primary GraphQL points are separate from its REST budget and other installations' points; secondary limits can hold REST and GraphQL together.
  Keep installation tokens in process memory: a shared token would not increase GitHub's budget and would put live credentials in Postgres and its backups.

- <a id="github-proxy-memory"></a>Each process keeps its own GitHub proxy cache, so two processes can answer the same read differently for a while.
  Treat a repository's installation as a refreshable cache entry, because moving the App to another installation must not leave a process using the old installation indefinitely.
  Judge the shared route roster's expiry by the database's clock, so that processes whose host clocks differ agree on whether a stored answer is fresh.
  Session cookies, the sign-in state and the merge-group cancel worker's claims are judged by each host's own clock, so keep the hosts' clocks synchronized.

- Times that one process writes and another compares come from the database's clock, never a host's:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the "snooze must be in the future" check, as the delivery claims' lease, the route roster's age and the GitHub rate limits are.

- The keyword fill stays on one holder because it pauses for slow answer reads on that holder's own process; taking a lease per batch would let it escape that pressure by moving to another process.

- <a id="parent-status-repair"></a>The parent status repair reopens each closed issue of a listed project with an open descendant, and changes no links.
  A read or reopen that fails in the parent status repair, other than by a stop signal, ends the migrate run or the step-off boot with exit 1 and writes no new receipt: on Kubernetes the migrate Job's failure stops the Deployment's update (elsewhere, do not roll out after a failed run), and a failed step-off boot keeps that process from serving.
  Fix the failure and run it again.
  To restore serving with the rule disabled for the affected project, remove its key from `DISPATCH_PARENT_STATUS_RULE_PROJECTS` and run it again.
  If the open descendant of an issue that the repair could not reopen should be closed, or no longer belongs below that issue, close it or change its parent before retrying the repair.

- Use `server_build_announcements` rather than a retained bus message to establish an announced build's event support, because the bus message can expire.
  No step or plan record names the build that wrote it; a build's `announced_at`, and its latest start in `text_tree_builds`, place its window.
  Neither time identifies every writer: a process with an expired heartbeat can still serve, and a build can write during a roll before the registry agrees on its announcement.
  An announcement does not show that the roll finished, and a build that is never announced can have written too: look for it in `text_tree_builds`; a build from before that table can have no row.
  With `DISPATCH_MIGRATE_STEP=on`, start the announcer only after readiness opens, because its agreeing pass can change `project_rank_orders`.

- If NATS confirms at the start's own read that `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
  Provision the stream before starting Dispatch, normally by starting a shared listener on that bus.
  The metric `envoy_dispatch_nats_stream_missing` is `1` when it is missing and `0` when present, keeps its last value while NATS is down, and has no sample before the first read that could tell or while the last read that reached NATS could not, and no metric family when NATS is disabled.

- A [sign-in issuer](/legion/dispatch/server/identity/) or [service-account issuer](/legion/dispatch/server/credentials-and-scopes/#bearer-credentials) that cannot be reached is discovered in the background.
  Until then only what needs it answers `503`.
  `/healthz` reports `nats`, `missing_streams`, `signin` and `service_tokens`, and none of these fields fails the probe.
  `missing_streams` is `[]` when the last accepted stream read found `ENVOY_NOTIFICATIONS`, `["ENVOY_NOTIFICATIONS"]` when it found no stream, and `null` when presence is unknown or NATS is disabled.

Document rooms use Postgres, not NATS, so a bus outage alone does not stop room sync.
Yjs updates commute, so admitted appends from different processes can converge through stored history without a message-bus relay.
A browser's edit from a room behind a compaction is usually still accepted, because the fold keeps every item the edit builds on.
Room sync takes membership from the named listener connections, not `server_processes`: a registered process can be draining or reconnecting and unable to hear, which would make queries wait out `roomQueryWait`.

- **Edits.**
  Every durable change notifies `dispatch_doc_head` (`{"r": artifact id, "v": head, "p": process id}`) and `dispatch_doc_changed` (the bare artifact id, which the earlier build reads) from inside the transaction that wrote it.
  Every other process that holds a room of the document reads the stored rows its room does not hold from `doc_updates` and applies them as one batch.

The awareness relay observes each room directly because ygo's outbound lane keeps only its latest awareness blob, which can replace another client's change before it crosses processes.
Each `api` process needs its own live-view notifications and recomputation because it serves its own browser connections; sharing that work would require a cross-process cache.
Store each build's dashboard assets in Postgres so a process of another build can serve the content-hashed chunks an open tab requests during a roll or rollback.
Some test-hook calls fan out across processes because the request can reach a different process from the sockets or documents they must affect.
Split large test-hook calls across notifications because PostgreSQL's `NOTIFY` payload must be shorter than 8000 bytes.
Use a document socket upgrade's `X-Dispatch-Process` header to check which host a load-balanced connection reached.

`maxAwarenessClientsPerSocket` leaves room for echoes because Hocuspocus sends every client touched by an awareness update, including other readers whose presence the tab just received.
Discarding an echo loses no new presence state, while bounding the clients that a socket holds at once bounds the cursors that it shows, but not how often it can notify.
A room's limits on awareness clients and bytes are a last resort: at the default `DISPATCH_MAX_DOC_CONNECTIONS` they stand above what real readers put in a room, so that they refuse none of them.
A room asks the other processes for their readers' states when a reader joins it, so that a reader who opens second sees the first reader's cursor at once.
`awarenessExpiry` removes a cursor relayed from a process that stopped without a word.
Free a departed client's entry at once (`reclaimAwarenessSlots`): ygo keeps it for two expiries, and until then it counts against the room's limit on clients.
Relay a client's removal at the last clock recorded for that client, because a process drops an entry whose clock is lower than the one it holds and would keep showing the cursor.

Settlement resumption can share one lease because each settlement reads the current document under its lock, whichever process runs it.
Persist each settlement try so the next lease holder keeps the same order instead of starting again with the first documents.
A leased fill with an end takes its lease with no period, because its progress row says when the job is complete, except the display-tree fill, which runs hourly.
A standby of a fill with an end retries so a dead holder does not leave the job unfinished until another boot; it stops until a restart if the progress row is missing.
Keep display-tree fill concurrency within the work its pool can serve: the next batch waits for the preceding store, and at most two text readings run together.
That fill picks its batches by primary key, because no time index covers the rows that it reads.
A batch of findings can build the full set of findings again even when its cursor is past most of them, because the limit bounds the rows returned and not that work.
The maintenance sweep needs a timer because neither a deadline passing nor a process dying commits a notification; its sweeps share a lease connection because each independent leased loop would need another reservation.

**Each process holds its own database connections.**
A process opens only the pools and listeners of its roles, at the default sizes or those its `DISPATCH_POOL_SIZE_*` settings give; [Roles](/legion/dispatch/running-dispatch/#roles) gives each pool's roles, default size and floor, and each role set's connections at the default sizes.
The [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) give the default pool sizes and the maximum connections of a process that runs all three roles.

Before scaling or rolling, size `max_connections` for every process that can hold connections at the same time.
Include surge pods, terminating pods, PostgreSQL's reserved slots and other database clients.
The [deployment component](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#gcpdispatch) defines the rollout and shutdown controls.
Increase database capacity before starting processes whose combined connection demand would exceed it.

Use direct PostgreSQL connections rather than a transaction-mode pooler.
A lease that a loop holds for a pass (`duty.Exclusive`) is a session-level advisory lock tied to one backend, while [transaction pooling](https://www.pgbouncer.org/features.html) can assign the next transaction to another backend and does not support session advisory locks or `LISTEN`.

A test process given `DISPATCH_TEST_POOL_BUDGET`, which a real deployment's start refuses, opens no more connections than that budget, each pool scaled toward the smallest size that still serves its callers (`store.ScaledPoolSizes`), so that the processes a test suite starts fit a test server smaller than production's sizes need (`cmd/dispatch/connection_ceiling_test.go`).

**A connection is closed after its next response once it is 60 seconds old** (`maxConnAge`, `cmd/dispatch/conn_age.go`):
that retires reused HTTP connections, so new processes receive traffic.
`maxConnAge` redistributes load rather than draining shutdown: Go's HTTP server disables keepalive reuse when `Shutdown` begins.
It does not retire a hijacked WebSocket or close an idle connection.
A client can race an idle connection's close; a proxied `POST` can then receive `502`, so a failed answer does not establish whether a write ran.

Keep `idleTimeout` above Google's [fixed 600-second backend keepalive](https://cloud.google.com/load-balancing/docs/l7-internal#timeout-keepalive-backends) for an internal Application Load Balancer.
Closing the backend connection first can race the balancer's next request and produce `502`.

Set `preStopSeconds` long enough for endpoint removal to reach the proxies and load balancers before SIGTERM stops new connections.
The kubelet runs the hook before sending SIGTERM, but spends both the hook and the server's `stopGrace` inside `terminationGracePeriodSeconds`, so raise that grace period when raising the wait.
The [deployment inputs](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md) define these controls.

### Two builds at once

- **Request bodies.**
  By default Dispatch ignores a JSON body member that the route does not declare, because a newer build's page or command can reach an older build during a roll.
  Some routes refuse one instead, such as a delegated token's write and `POST /projects/{key}/results`.
  A member whose loss changes the requested action needs a new route unless an exception below makes ignoring it safe: an older build can ignore an undeclared member and act without its guard.
  A task attestation naming a pull request uses `PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}` on either API version, so a build without that route refuses it instead of storing it under no pull request.
  Once a writer uses the named route, do not roll Dispatch back to a build without it: that build cannot read named evidence or keep the runs that revoke earlier passes.
  A Dispatch that serves numeric task sizes requires every consuming daemon to include `43928698342277ea5c06069c2241f43becdad700` or a later compatible build: the earlier decoder accepts only JSON strings, so a number fails its plan read.
  Roll Dispatch back no earlier than `legion-envoy-v40.3.0` while stored tasks have sizes: that release reads the plain minute count, whereas `legion-envoy-v37.0.0` requires an `h` or `m` suffix.

- An existing route may take such a member when the caller requests no other change and a server that ignores the member changes nothing.
  The caller must require an explicit acknowledgement of that member before reporting success, even when the requested change is a no-op.
  Deploy Dispatch before the daemon when introducing attestation block identities, and enable the verification check only after both sides and the gated plans use them ([attestation rollback procedure](https://github.com/cybermonklabs/legion/blob/main/docs/rollbacks/20261222161400_attestation_block_identity.md)).
  Keep a retired request member declared and refuse it by name, so an older caller is not silently served without it.
  The status change's `include_parent` is one exception: it stays declared, and no route moves a parent for it.
  A Rewrite must refuse undeclared instructions rather than apply the person's request without them; extending either Rewrite request therefore needs a new route.

- **Routes.**
  Remove a route only in the release after the one that stops calling it, so callers still serving during a roll can use the previous build.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it, so an older server does not have to guess what the new value means.
  On a route whose query Dispatch decodes against its declaration, a new query key is reader-first too, because an older build refuses a key that the route does not declare (`400 QUERY_KEY_UNKNOWN`), unless the client answers that refusal with a read that the older build serves, as the `dispatch` command does for `reference` on a project's documents (`listProjectDocuments`).
  An older build ignores a request header that it does not know, so the agent history probe opts in with one.

- **Socket frames.**
  A subscribe frame's `resume` must refuse members it does not understand rather than ignore them, because dropping part of a resume token can restart a view at another point.
  Only its top-level members are checked: an older build drops a new member of `revs` and resumes from the rest.
  An older build answers a new frame type or view kind `INVALID_FRAME`, and the page then reconnects only if the frame names a subscription that it holds: make the page keep that subscription and send it again after the reconnect.

- **Response members.**
  A new response member must be optional to older readers, and a newer reader must tolerate its absence from an older server, so either server can answer during a roll.
  An acknowledged-only request above is an exception: an answer without the acknowledgement is its explicit refusal.
  Remove a response member only once no serving page or command needs it.

- **Stored documents.**

  - Stage a new element for reading before creation, so a build still serving beside its writer can preserve it.
    The manifest's `since`, `creatable_since` and, for issue-tree needs, `issue_tree_creatable_since` define that boundary.
    Keep `attests`, `workspace` and issue-tree needs staged until the consuming daemon reads each; defer still-staged creation past an unrelated schema raise so that raise alone cannot enable the writer.
    In particular, creating `workspace` before every consuming daemon uses it would let an older daemon put the task in a working copy it chose itself.

  - If the newest block-schema migration is `20261222142100`, its down file and deletion of its `schema_migrations` row run in one transaction to restore schema 21 without deleting nodes or tuples.
    Do not use that procedure after `20261224021908`: its `component` and `conclusion` remain at version 23, which the schema reader takes as the maximum.
    Rolling the image back does not require that down file: an older manifest filters out elements it cannot read, but a document holding one still needs a compatible build.

  - Keep an element readable while stored documents may hold it.
    A replacement or rebuild of a document refused as `DOC_NEWER_CONTENT` is refused too, because this build cannot read all of it: serve it with a compatible build.
    A document socket admitted read-only does not become writable on that connection; reload to obtain a new admission after the incompatible build leaves.

- **Stored documents: renderings.**
  A renderer change and a reference-grammar change are reader-first too, so an unchanged document is not versioned merely for a different rendering and a rewrite preserves references to unknown node kinds.

- **Stored documents: the document socket.**
  The document socket's creation bound makes a newer page read-only soon after a rollback where the page can create an element with a higher `since` than any that a live process creates.
  In production, a revoked socket attempts a `4412` (`DOC_ADMISSION_REVOKED`) close, waiting at most one second for the frame in flight; if the close frame cannot be written in that time, the peer receives none and reports `1006`.
  The provider reconnects on either code and syncs again, so that second bounds the close-frame attempt, not how long a slow peer takes to receive queued bytes or finish syncing.

- **Stored documents: the test of a revoked slow page.**
  Measure the revoke on the server, not by the time a stalled peer finishes draining its TCP receive window: the latter depends on the host's TCP pacing, a few kilobytes for each zero-window probe and about 200 ms between probes on a loaded runner.
  Do the test's database work before waiting for a stalled write, and hold that write from returning until the page reads (`serverSocket.holdReturn`): a stalled write can return while the page's kernel still takes bytes, and the revoke would then find no frame in flight.
  Judge which frames came after the revoke by the connection's own frame count, not by write times, so that the order of the revoke and the frames decides.

- **Stored documents: ygo's encoding.**
  Deploy an encoding-changing ygo upgrade with no incompatible server running: once the new writer starts, a server that cannot decode its updates is already too old for reader-first staging to protect it.
  A two-build test of already deployed encodings does not prove that upgrade safe.

- **Stored versions.**
  Once any build has written a version as a delta row, the lowest build a rollback can go to is the first release that carries migration `20261222010750_server_processes_version_forms`: a build before it reads a delta row as a file version, since a row with no `markdown` is a file version to it.
  Read version text only through `internal/dispatch/versions`: a delta row holds no `markdown`.
  Put each new compatibility registration in a table of its own without a foreign key to `server_processes`, as version forms and rank lock order are, because a new column or such a key would lock the registry and wait for heartbeats.
  Keep version-form metadata separate from `artifact_versions` to avoid an `ALTER TABLE` lock that queues behind older readers; a foreign key would also lock that existing table.

- **NATS.**
  Retire a stream subject only after no deployed build needs it; reconciliation cannot decide when callers are gone, so it keeps a deployed subject that its own list lacks, unless the subject captures role lanes or overlaps one of its own.
  A configuration change of the delivery or job durable needs a new `consumerConfigGeneration`, so an older intake that finds the durable at a takeover preserves the newer configuration instead of reverting it.
  The Legion state intake's durable carries no generation, so there an older intake does revert it; the CI intake's three durables carry none either, and no takeover changes them.
  A takeover of a push durable must use a fresh deliver subject, even when keeping the durable, because the old NATS client's reconnect can resubscribe to its former subject.
  An intake's nominal takeover window is not a bound on a PostgreSQL stall, because takeover must execute database statements.
  Keep `IntakeWriteDeadline`: nats.go writes while holding the connection mutex that `Client.Close` needs, so a write to a frozen link can hang shutdown.
  Reset a connection that carries an unconfirmed hand-back whenever it closes, at a shutdown and at a reconnect as well as when its hold is lost: an ordinary close can still send kernel-buffered bytes to the next holder's durable, which would hand the message out twice.

- **Messages.**
  An unknown member may be ignored, so data whose loss changes a message's meaning must ship as a new type or kind.
  A durable consumer must acknowledge a type or kind it does not know; otherwise a newer writer causes redelivery throughout the roll.
  Remove a member or kind only after no running build needs it.
  New envelope `source`, `urgency` and `expects_reply` values are reader-first, because an older listener can refuse the whole envelope rather than ignore the value.

- **Settings.**
  Key periodic passes by both lease and period, so builds using different intervals do not make each other's ticks look unserved.

- **SQL.**
  The previous build must keep reading and writing the migrated schema: spread a change over releases by the [store rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases).

- Before a rollback to a build that predates migration `20261202072449_search_text_versions_spec`, first start a process of the target build, whose registration at 0 holds the keyword fill's narrowing pass, or stop every process.
  Then run `envoy-dispatch keyword-versions-restore`, which writes every narrowed version whole again and deletes every mark, and roll back only once it reports none left: exit 0 and `failed=0`.
  Starting the target process or stopping the fleet first prevents a serving newer fill from narrowing the restored rows again.
  Keep the target process up until the last newer process has stopped.

- **Owner locks.**
  Both builds must take the same owner lock before reading an issue, document or project for a write, so each decides from the other's committed changes.
  A browser edit's append takes the document's room lock alone.
  A build that changes how it serialises an owner's writers registers a new protocol and keeps taking what the protocols still live take.

- **Board moves between equal neighbours.**
  Try a project's rank key without waiting while holding issue owner locks; on contention, roll back before waiting for that key, so a rank-first writer cannot complete a lock cycle.
  Lock the unnamed far-side neighbour too, because a concurrent move can rewrite the issue where the move will land.
  Write the rewritten ranks in the final write phase, so rank allocation alone does not assign a transaction id during document work or external reads.

- **Retiring the owner lock gate.**
  Registration refusal cannot stop a protocol-0 process already serving with a failed heartbeat, so the rollback floor remains required.
  Stop the processes that migration `20261221082654_owner_lock_gate_retired` names, and those of each build that it names, and boot again after the latest time its refusal gives; with the migrate step on, run `envoy-dispatch migrate` again instead.
  A stop can start a new window, so a second refusal can give a later time.
  The guard includes a window after a publish with no recorded departure because an older build can begin owner writes before registering.
  Once the migration has applied, a protocol-0 server that publishes its web files is refused at that publish, before such writes; one that does not (no web files, or a build before `0136`) can still write before its registration is refused.
  The guard's registry window is the time before a silent process can be pruned plus the hour in which a departed build still counts.
  A passing guard is not proof that an old process ended: it can miss a process cut off for more than about 70 minutes, a slow boot after its publish window, a process with no retained dashboard row, or a build whose dashboard row a protocol-1 build stored first.
  Keep `owner_lock_fleet`, `owner_lock_fleet_read` and `owner_lock_legacy_mark` until a release after the gate-retirement release, because an earlier `owner_lock` call already in flight can resume after the migration and still need them.


- **Operator commands.**
  Run subcommands from an image at or above the rollback floor: they do not register, so fleet admission cannot exclude an unsafe operator binary.
  A deployment step also needs an image that implements the subcommand; an older image exits 2 rather than serving.
  Run `census` with `--store` for the [graph-store census](/legion/dispatch/server/store-census/); its no-flag form exits 2 and is not a migration check.
  Run a file move only after the server rollout completes; `replaceUnderHold` lets an apply finish before that, so it cannot establish this ordering.
  A restore that turns the bucket off instead runs with every server stopped ([Moving uploaded files to the bucket](/legion/dispatch/server/moving-uploaded-files/)).
  Do not infer a file-backfill Job's completion from an apply returning when that Job carries `pulumi.com/skipAwait=true`.

<<<<<<< 9d9073f1efed6968febdc3035a697a401808586f
The two-build test checks this rule (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild,testhooks ./cmd/dispatch`, in Bazel `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`).
That target is `medium`, and CI runs only `small` tests.
In CI, two smaller checks run the previous release on this tree's schema.
`//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts it there and calls its API.
`//packages/dispatch:e2e_cross_build_previous` and its siblings migrate the database to that schema while the release serves the web app.
See [Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) for commands to compare builds and collect restore evidence.
`packages/envoy/scripts/build-dispatch-build.sh` builds the previous release from its commit, and the test runs it beside this tree on one Postgres, cloned at this tree's schema, and one NATS whose notification stream the test provisions.
It drives each build's `dispatch` command against the other build's server, reads and edits each build's stored documents and opens their document socket on the other build, passes messages both ways while it checks that the stream and consumer settings stay as they are, and races a write of each build on one issue, the previous build's committing first.
The [document-node tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_nodes_test.go) describe the removal/create orders each build pairing can run and the node statements each order must leave.
Where the previous build removes a document's row, as a build before the deleted mark does, the orders cover its removal of a document this build made and a create at the freed address.
This build's removal deletes the row too and states its node gone in the same transaction (`removeArtifact`), so no live node stands behind a removed row and the census names nothing.
Beside a build that writes no document nodes, they hold the census to naming a removed document's node `orphaned`, the backfill to leaving it, and this build's own passes, the block-index tick's object pass and the decisions step's phase 1, to curing every row the previous build left once that build stops.
Beside a build whose removals write document nodes, they hold each node to that build's own statement and the census to naming none.
The same-tree pairing (`//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test`) runs this tree as the previous build too, whose removal deletes the row and states its node gone as this build's does.
A build of the deleted mark keeps the row, marks it deleted and removes no row, so beside it the orders of a removal skip and this build's own removal covers the pairing.
Through the previous build it adds a decision, a reading and an ask's `shaped` to a spec this build wrote holding each (`twobuild_typed_nodes_test.go`): beside a build that creates none of them, it reads that the version holds none of their typed facts and holds this build's passes, once that build stops, to stating every one; beside one that creates them, it holds that build's own write to stating them.
On a database the previous build alone migrated, at its schema, it records what the previous build answers for every version it wrote through each route that returns version text, at the present and at a past time, and holds this build, once its migrations have run there, and the previous build beside it to the same answers; then each build writes versions, the CLI of each reads them, and each build reads every version the other wrote (`twobuild_versions_test.go`).
Beside the previous release, `TestTwoBuildsKeepThePriorityMembersEqualToTheWalk` in `twobuild_priority_members_test.go` checks the census and expected rows of `priority_members` after each write to priority membership, issue parents and stored issue fields.
It compares this build's `GET /api/v1/priorities` answers, including the project-filtered and summary forms, with the previous build's answers, allowing fields this build adds.
Its negative controls change a stored row and require the read to expose that change; its newest-event check includes an append through the previous build.
Beside the previous release it holds that this tree's delete writes no mark (`TestTwoBuildsS1WritesNoDeleteMark` in `twobuild_documents_test.go`): at `/api/v1` and `/api/v2`, a delete of a written document, and of one a release of the marked delete deleted and restored before, answers 409 `ARTIFACT_NOT_UNTOUCHED` for a person who names no page, for a page that holds the document-delete capability and for an earlier page, adds no row of `artifact_deletions`, and leaves the count of deletes and the document as they stand.
The delete-mark test hook stands in for that earlier delete and restore, since this tree serves no delete that marks.
The row sends the table through the previous build too where that build answers a restore of a live document 409 `RESTORE_NOT_AVAILABLE`, and through this tree alone beside a release that serves the marked delete (200) or a build before the restore route (404 `NOT_FOUND`, no route); any other answer fails the row.
Beside the previous release, `TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` in `twobuild_issue_resolved_test.go` checks that the census of `issue_resolved` matches the walks after each write to an issue's parent, priority, repository or component attachment.
It compares this build's listing and page with their walks at a cut taken after the write, excluding members the historical response names as absent, and checks that the previous build lists the same issue keys.
It also stops this build, writes through the previous build alone, and starts this build again to check the rollback and roll forward.
Beside the previous release, [`TestTwoBuildsKeepADependencyBothWays`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_dependencies_test.go) checks the dependency list on issues of one project.
Its `current_server_to_previous_server` case writes the same list under `needs` and `blocked_by` on this server and reads it back under `blocked_by` on the previous server.
Its `previous_server_to_current_cli` case writes `blocked_by` on the previous server, reads that answer with this tree's `dispatch read`, and checks the `blocked_by` that `dispatch api` prints.
Its `current_cli_to_previous_server` case runs this tree's `dispatch issue-update` with `--blocked-by` and with `--clear-blocked-by`, and each exits 2 before any HTTP request, names `dispatch issue blocker add` and `dispatch issue blocker remove`, and keeps the issue's nonempty dependency list.
Against an earlier build that ignores `needs_add` and `needs_remove` and answers without `needs_change`, each blocker command exits 1, says that the server is older than the command and that the links did not change, and keeps that list.
Both commands cover a request that would change a link and one already satisfied, since an unchanged list alone cannot prove that the server understood the request.
The case reads `needs` when present, else `blocked_by`, and requires both lists to agree when both are answered.
It probes each server directly for merge support, requiring it from the current server.
Against a previous build that supports merges, including the same-tree pairing, the blocker commands instead exit 0 and print the resulting list and the added, removed or unchanged keys; every case keeps at least one dependency.
It also runs the page admission across the earlier build's departure.
Beside the previous release, a page of this tree is admitted by that release's numbers, and it stays writable throughout when they are this tree's own.
For the owner lock refusal rows (`twobuild_owner_lock_test.go`) `build-dispatch-build.sh` also builds the protocol-0 release `legion-envoy-v30.20.2`, the first-rollout build, with `--commit edb69e0d7588ec037847182e74a04a343a0664c9`: the tests require its dashboard publish and its registration to fail on a migrated database, and require this build's migration to refuse while that release still serves.
The test ages the build's departure time, and its publish before it, past the hour after that release stops, then starts this build and requires a new boot of the protocol-0 release to be refused at publication.
That tag is lightweight and can move, so the commit is the pin: the test fails a first-rollout build of another commit (`firstRolloutRelease` in `twobuild_harness_test.go`), and `packages/envoy/scripts/dispatch-build-prepare.sh` fails when the tag names another commit (`FIRST_ROLLOUT_COMMIT` of `dispatch-build-pins.txt`).
The browser target `//packages/dispatch:e2e_cross_build_previous_transport` runs each build's page against the other build's server and checks whether the live registry's schema numbers admit the document as writable or read-only (`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`, `pageWritable`).

Every healthy Dispatch-server launch records that instance's `/healthz` commit with the SHA-256 of its executable, read through `/proc/<pid>/exe` on Linux and checked against the launch input's file identity.
Ordinary current-side servers carry the checkout's actual commit; the forward-repair registry control and the same-source control keep their deliberate empty stamps and are identified as controls.
When the earlier build is this checkout's commit, as in `dispatch_twobuild_same_test`, this checkout's server runs unstamped as the same-source control, and its records name that control, `same-source-pair` (`twoBuildCurrentBeside` in `twobuild_pairs_test.go`): stamped, both servers would register one commit, each would count the other as its own build, and the pair would run none of the paths only a roll reaches.
Its binary keeps its current-build receipt, as the stamped server's does.
Each CLI invocation records the self-contained `dispatch.js` bundle it runs: the historical bundle or this checkout's bundle, built once through `packages/envoy-client/scripts/build-dispatch-cli.sh` without installing dependencies.
This checkout's bundle is no control beside either server: its records name the checkout and its commit, and no control.
These small JSON files go under `TEST_UNDECLARED_OUTPUTS_DIR`, or the existing `EVIDENCE_DIR` / base64-log convention outside Bazel, with test and invocation identities and the original historical build variable and directory.
A skipped row retains no consumption records.
The records bind consumed bytes to a process stamp or CLI invocation; matching hashes alone do not prove a commit.
An earlier build's link is its native build spawn and receipt, paired through that original build-directory input.
This checkout's `envoy-dispatch` and `dispatch.js` are built inside the test spawn (`cmdtest.BuildStamped`, or `cmdtest.Build` for the same-source control, and `build-dispatch-cli.sh`), so that spawn writes a `twobuild-current-build-<uuid>.json` receipt for each built file (`twoBuildCurrentBuild` in `twobuild_consumption_test.go`), by the same convention as the records.
A receipt holds the run id, the component, its absolute path, SHA-256 and size, the builder and the directory it ran in, the commit the checkout stood on (which a stamped binary also carries as its `-X` stamp, and the same-source control's binary does not), and the SHA-256 and size of `git status --porcelain=v1 -z` in that checkout.
It is written once per built file in a test process and stays when the row that first asked for the build skips, since later rows consume the same build; a failure to write it fails that row and every later row that asks for the same build.
A reader joins each ordinary current record to the receipt with the same run id, component, path and SHA-256, and compares the receipt's commit with the `GITHUB_SHA` in the test spawn's environment, which Bazel's execution log records.
A changed checkout still runs: its receipt records a non-empty tree status, and the reader refuses that receipt.
Neither link shows which sources the compiler read.
||||||| 9cfd531a978
The two-build test checks this rule (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild ./cmd/dispatch`, in Bazel `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`).
That target is `medium`, and CI runs only `small` tests.
In CI, two smaller checks run the previous release on this tree's schema.
`//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts it there and calls its API.
`//packages/dispatch:e2e_cross_build_previous` and its siblings migrate the database to that schema while the release serves the web app.
See [Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) for commands to compare builds and collect restore evidence.
`packages/envoy/scripts/build-dispatch-build.sh` builds the previous release from its commit, and the test runs it beside this tree on one Postgres, cloned at this tree's schema, and one NATS whose notification stream the test provisions.
It drives each build's `dispatch` command against the other build's server, reads and edits each build's stored documents and opens their document socket on the other build, passes messages both ways while it checks that the stream and consumer settings stay as they are, and races a write of each build on one issue, the previous build's committing first.
The [document-node tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_nodes_test.go) describe the removal/create orders each build pairing can run and the node statements each order must leave.
Where the previous build removes a document's row, as a build before the deleted mark does, the orders cover its removal of a document this build made and a create at the freed address.
This build's removal deletes the row too and states its node gone in the same transaction (`removeArtifact`), so no live node stands behind a removed row and the census names nothing.
Beside a build that writes no document nodes, they hold the census to naming a removed document's node `orphaned`, the backfill to leaving it, and this build's own passes, the block-index tick's object pass and the decisions step's phase 1, to curing every row the previous build left once that build stops.
Beside a build whose removals write document nodes, they hold each node to that build's own statement and the census to naming none.
The same-tree pairing (`//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test`) runs this tree as the previous build too, whose removal deletes the row and states its node gone as this build's does.
A build of the deleted mark keeps the row, marks it deleted and removes no row, so beside it the orders of a removal skip and this build's own removal covers the pairing.
Through the previous build it adds a decision, a reading and an ask's `shaped` to a spec this build wrote holding each (`twobuild_typed_nodes_test.go`): beside a build that creates none of them, it reads that the version holds none of their typed facts and holds this build's passes, once that build stops, to stating every one; beside one that creates them, it holds that build's own write to stating them.
On a database the previous build alone migrated, at its schema, it records what the previous build answers for every version it wrote through each route that returns version text, at the present and at a past time, and holds this build, once its migrations have run there, and the previous build beside it to the same answers; then each build writes versions, the CLI of each reads them, and each build reads every version the other wrote (`twobuild_versions_test.go`).
Beside the previous release, `TestTwoBuildsKeepThePriorityMembersEqualToTheWalk` in `twobuild_priority_members_test.go` checks the census and expected rows of `priority_members` after each write to priority membership, issue parents and stored issue fields.
It compares this build's `GET /api/v1/priorities` answers, including the project-filtered and summary forms, with the previous build's answers, allowing fields this build adds.
Its negative controls change a stored row and require the read to expose that change; its newest-event check includes an append through the previous build.
Beside the previous release it holds that this tree's delete writes no mark (`TestTwoBuildsS1WritesNoDeleteMark` in `twobuild_documents_test.go`): at `/api/v1` and `/api/v2`, a delete of a written document, and of one a release of the marked delete deleted and restored before, answers 409 `ARTIFACT_NOT_UNTOUCHED` for a person who names no page, for a page that holds the document-delete capability and for an earlier page, adds no row of `artifact_deletions`, and leaves the count of deletes and the document as they stand.
The delete-mark test hook stands in for that earlier delete and restore, since this tree serves no delete that marks.
The row sends the table through the previous build too where that build answers a restore of a live document 409 `RESTORE_NOT_AVAILABLE`, and through this tree alone beside a release that serves the marked delete (200) or a build before the restore route (404 `NOT_FOUND`, no route); any other answer fails the row.
Beside the previous release, `TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` in `twobuild_issue_resolved_test.go` checks that the census of `issue_resolved` matches the walks after each write to an issue's parent, priority, repository or component attachment.
It compares this build's listing and page with their walks at a cut taken after the write, excluding members the historical response names as absent, and checks that the previous build lists the same issue keys.
It also stops this build, writes through the previous build alone, and starts this build again to check the rollback and roll forward.
Beside the previous release, [`TestTwoBuildsKeepADependencyBothWays`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_dependencies_test.go) checks the dependency list on issues of one project.
Its `current_server_to_previous_server` case writes the same list under `needs` and `blocked_by` on this server and reads it back under `blocked_by` on the previous server.
Its `previous_server_to_current_cli` case writes `blocked_by` on the previous server, reads that answer with this tree's `dispatch read`, and checks the `blocked_by` that `dispatch api` prints.
Its `current_cli_to_previous_server` case runs this tree's `dispatch issue-update` with `--blocked-by` and with `--clear-blocked-by`, and each exits 2 before any HTTP request, names `dispatch issue blocker add` and `dispatch issue blocker remove`, and keeps the issue's nonempty dependency list.
Against an earlier build that ignores `needs_add` and `needs_remove` and answers without `needs_change`, each blocker command exits 1, says that the server is older than the command and that the links did not change, and keeps that list.
Both commands cover a request that would change a link and one already satisfied, since an unchanged list alone cannot prove that the server understood the request.
The case reads `needs` when present, else `blocked_by`, and requires both lists to agree when both are answered.
It probes each server directly for merge support, requiring it from the current server.
Against a previous build that supports merges, including the same-tree pairing, the blocker commands instead exit 0 and print the resulting list and the added, removed or unchanged keys; every case keeps at least one dependency.
It also runs the page admission across the earlier build's departure.
Beside the previous release, a page of this tree is admitted by that release's numbers, and it stays writable throughout when they are this tree's own.
For the owner lock refusal rows (`twobuild_owner_lock_test.go`) `build-dispatch-build.sh` also builds the protocol-0 release `legion-envoy-v30.20.2`, the first-rollout build, with `--commit edb69e0d7588ec037847182e74a04a343a0664c9`: the tests require its dashboard publish and its registration to fail on a migrated database, and require this build's migration to refuse while that release still serves.
The test ages the build's departure time, and its publish before it, past the hour after that release stops, then starts this build and requires a new boot of the protocol-0 release to be refused at publication.
That tag is lightweight and can move, so the commit is the pin: the test fails a first-rollout build of another commit (`firstRolloutRelease` in `twobuild_harness_test.go`), and `packages/envoy/scripts/dispatch-build-prepare.sh` fails when the tag names another commit (`FIRST_ROLLOUT_COMMIT` of `dispatch-build-pins.txt`).
The browser target `//packages/dispatch:e2e_cross_build_previous_transport` runs each build's page against the other build's server and checks whether the live registry's schema numbers admit the document as writable or read-only (`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`, `pageWritable`).

Every healthy Dispatch-server launch records that instance's `/healthz` commit with the SHA-256 of its executable, read through `/proc/<pid>/exe` on Linux and checked against the launch input's file identity.
Ordinary current-side servers carry the checkout's actual commit; the forward-repair registry control and the same-source control keep their deliberate empty stamps and are identified as controls.
When the earlier build is this checkout's commit, as in `dispatch_twobuild_same_test`, this checkout's server runs unstamped as the same-source control, and its records name that control, `same-source-pair` (`twoBuildCurrentBeside` in `twobuild_pairs_test.go`): stamped, both servers would register one commit, each would count the other as its own build, and the pair would run none of the paths only a roll reaches.
Its binary keeps its current-build receipt, as the stamped server's does.
Each CLI invocation records the self-contained `dispatch.js` bundle it runs: the historical bundle or this checkout's bundle, built once through `packages/envoy-client/scripts/build-dispatch-cli.sh` without installing dependencies.
This checkout's bundle is no control beside either server: its records name the checkout and its commit, and no control.
These small JSON files go under `TEST_UNDECLARED_OUTPUTS_DIR`, or the existing `EVIDENCE_DIR` / base64-log convention outside Bazel, with test and invocation identities and the original historical build variable and directory.
A skipped row retains no consumption records.
The records bind consumed bytes to a process stamp or CLI invocation; matching hashes alone do not prove a commit.
An earlier build's link is its native build spawn and receipt, paired through that original build-directory input.
This checkout's `envoy-dispatch` and `dispatch.js` are built inside the test spawn (`cmdtest.BuildStamped`, or `cmdtest.Build` for the same-source control, and `build-dispatch-cli.sh`), so that spawn writes a `twobuild-current-build-<uuid>.json` receipt for each built file (`twoBuildCurrentBuild` in `twobuild_consumption_test.go`), by the same convention as the records.
A receipt holds the run id, the component, its absolute path, SHA-256 and size, the builder and the directory it ran in, the commit the checkout stood on (which a stamped binary also carries as its `-X` stamp, and the same-source control's binary does not), and the SHA-256 and size of `git status --porcelain=v1 -z` in that checkout.
It is written once per built file in a test process and stays when the row that first asked for the build skips, since later rows consume the same build; a failure to write it fails that row and every later row that asks for the same build.
A reader joins each ordinary current record to the receipt with the same run id, component, path and SHA-256, and compares the receipt's commit with the `GITHUB_SHA` in the test spawn's environment, which Bazel's execution log records.
A changed checkout still runs: its receipt records a non-empty tree status, and the reader refuses that receipt.
Neither link shows which sources the compiler read.
=======
Use the commit pin rather than a movable release tag for the first-rollout compatibility build.
In a same-source comparison, keep the control server unstamped: if both servers register the same commit, neither exercises paths that distinguish builds.
For native two-build evidence, join each ordinary current consumption record to its build receipt by run, component, path and SHA-256, compare the receipt's commit with the commit checked out for the run, and reject a receipt with nonempty tree status.
A receipt with `declared` set carries no tree status: trust it only from a Bazel target, whose key holds the sources that the build was made from.
Matching hashes bind the consumed bytes but do not prove their source commit or which sources the compiler read.
Bazel's fixed test stamp preserves build caching; reading the checkout's real commit into that stamp would give each commit a different cache key.
The stamp is a commit that no release has, so every row still tells this tree from each release.
[Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) gives the commands.
>>>>>>> 1df2f77746cc40100deea381f2487376a832c4bc

The cacheable targets (`dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test`) declare this tree's side instead, so their key holds what it runs and no fact of the checkout or of git: `ENVOY_TEST_BINARIES` hands `cmdtest.BuildStamped` and `cmdtest.Build` their Bazel builds of `envoy-dispatch`, and of `envoy-dispatch-rank-cutover`, the delivery-rank cutover row's stamped build; `DISPATCH_CURRENT_CLI` names the `dispatch.js` of `//packages/envoy-client:dispatch_cli_bundle`, `DISPATCH_CURRENT_BROKER` names `//packages/envoy/cmd/cipherd:cipherd_twobuild` for the forward-repair broker, and `DISPATCH_CURRENT_COMMIT` is the commit the stamped server carries and the rows read as this tree's (`twoBuildCurrentSource` in `twobuild_consumption_test.go`).
That commit is a constant of the BUILD file, `1111111111111111111111111111111111111111`, which names no release, so every row still tells this tree from each release; a commit read from git would give each commit a key of its own.

A protection in the server's code, such as a generation, a hold or a lock, works fully only after builds that lack it have left, so avoid changing the guarded shape during the release that introduces it.
  For example, a build from before migration `20261225072844` does not check the lease generation that three loops check before they write ([Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md)), so while a roll from it runs, a late write of its processes, or of a process that one of them took a lease from, still commits.

Generation 9's retention durable covers every notification subject, including the GitHub continuous integration references and receipts that sessions read on their usual consumer.
An owning build leaves a stream stamped with a higher generation than its own as it is (`keepStream`).

## Native GitHub cost receipts

Keep opening-through-closing coverage of Dispatch's `github-native-cost-receipt/v1` receipts for the approved interval, including boundary-spanning attempts and their later prices.
Run the [native-cost reader's binary](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/githubrate/native-cost.md) directly, not through `go run`, which replaces its nonzero statuses with exit 1.
Do not treat sampled installation usage as a caller's charge or reading-only historical inputs as prospective evidence.
