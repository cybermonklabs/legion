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

Before deploying this version, deploy `legion-envoy-v102.3.0` or a later release to every serving Dispatch process, and check each process's commit through `/healthz`.
A process of a release before `legion-envoy-v102.0.0` can write no event beside this version.
A process of a release before `legion-envoy-v102.3.0` reads from `comment_thread_follows` who follows a comment's thread, and this version stores no row there, so that process misses each follow and leave that this version takes.
An open page shows a change made by the parent status repair in `migrate` within 15 seconds through the periodic reread.

Do not roll Dispatch back past `legion-envoy-v102.3.0` (`42f3fd732fbc`), the deployment's rollback floor; fix forward instead.
A build without cybermonklabs/legion#20182 reads the follows of a comment's thread from `comment_thread_follows`, and this version stores them in `graph_tuples` alone.
A build before `legion-envoy-v102.0.0` also reads or writes columns of `events` that this version has removed ([Migrations](/legion/dispatch/running-dispatch/#migrations)).
A build whose keyed layer lets an unresolved caller reach the handler can run a write without recording its key, so retrying a lost answer can write twice.
A priority change of an existing issue must take the deployment's dependency lock and its issue tree's lock as well as its owner lock: without the first a writer of an earlier build, and without the second one of its own build, can change the dependency graph while the priority write decides.

The qualified-need floor requires every serving process to support block schema 25.
The deployment owner confirms that a compatible process is ready, fences incompatible registrations, and verifies the departure of every incompatible listener in its serving inventory, including any whose registry rows were pruned.
Until the deployment records that confirmation, Dispatch refuses a new need into another issue with `400 PLAN_INPUT` and refuses a take of a task that needs another issue with `503 TASK_TAKE_FLEET_BEHIND`.
After confirmation, the database refuses registration below block schema 25, even after qualified authoring is disabled or all qualified needs are removed.

**A rollout that adds a project to `DISPATCH_PARENT_STATUS_RULE_PROJECTS` leaves a window until the last process of the previous configuration stops.**
An older build, or any build that does not list the project, can still accept writes that break the rule there after the new process repairs its trees.
The next `envoy-dispatch migrate` run, step-off start, or step-on start of a process whose roles include `worker` repairs them ([The parent status repair](#parent-status-repair)).
A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.

A model or thinking switch is a person's one-line direct post `/model <value>` or `/effort <value>`, as the live view sends.
It must be a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy.
Dispatch sends that shape with `connected_only` (`isSessionSwitchComment` in `api/conversations/relay_comment_intent.go`), because queuing it would change a stopped session's model at an unknown later time.

When a `worker` process is killed, another one takes over each loop that it held, once the hold or lease lapses.
Until that loop has caught up, Dispatch refuses a request that needs what the loop has not written yet, as whenever the loop is behind.
A new request succeeds afterwards, and a write with an `Idempotency-Key` needs a new key, since the old key keeps its `409`, except on the graph writes, whose key keeps no 4xx ([the keyed-write layer](/legion/dispatch/server/keyed-writes/)), so that the same key runs the request again:

- A search at a past time that the keyword fill has not reached answers `409 AS_OF_SEARCH_NOT_FILLED`.
  A search at the present time, or at a time that the fill has reached, is not refused.

- A request that needs the block index of a document whose newest version is not indexed yet, as after a write of more than 2,000 blocks, answers `409 BLOCK_INDEX_OWED`.

While Dispatch cannot tell that a killed process no longer holds a document, a request that must rebuild the document's history answers `409 DOCUMENT_LIVE` and writes nothing.
The rebuild that a person starts is refused in the same way while a process of another build is live, as during a rolling release.

What several processes share, and what each keeps of its own:

- One `worker` process publishes the events outbox at a time, and another takes over once its hold lapses or is released.
  A process that takes a lapsed hold first ends the replaced process's sessions that wait for their client inside a transaction begun before the lapse, and leaves work in progress to end.
  An outbox publish can repeat if its holder dies after NATS acknowledges it but before Postgres records it.
  JetStream's message-id deduplication lasts only `DeliveryDuplicateWindow`; it is not an exactly-once guarantee across crashes or ledger loss.
  A role claim's drain can run before an outbox keep reaches the lane; an edge claim starts no drain, so the copy can wait for a later handover while the holder receives newer events.
  The outbox's handover uses the drain's message id so JetStream can collapse their competing forwards.
  A failed handover read or forward needs a connection probe: a silent NATS connection can time out a read without reporting a connection change.
  An owner's topic send must precede its later session sends, other than the controller feed's, because a session following both subjects receives them in stream order.
  A stalled topic send therefore delays that owner's session copies too, and an owner with an unanswered send is left out of every other batch, but for a project's controller feed, which has a lane of its own.
  Up to four concurrent batches let unrelated owners proceed while a role forward waits for acknowledgement.
  Once every `worker` process's NATS client has reported itself disconnected for 3 seconds, a Retry answers `pending`, as a direct post's create does from the start of the loss; nothing is lost, and the intents go out once a `worker` process reconnects, each within its own bound (`model.DeliveryIntent.RetryDeadline`).
  A tried intent for a role ends 72 hours after its first try, and no try starts in the last 30 seconds of them (`model.RoleMaxTryAge`).
  For other intents, a first try within `model.IntentMaxRetryAge` of the commit keeps the end of that first day or the window bound, whichever comes first.
  One that nobody tried by then, including a post to a role, can still go out until the stream's duplicate window ends, counted from the earlier of its commit and its attempt's creation (`model.IntentSendWindow`).
  A message meant only for a running session still ends after its first day.
  A send can wait untried while a process of the release before holds the outbox, or after a rollback to that release, so these bounds must agree.
  No retry may pass the stream's duplicate window from its first try, after which the stream stores a repeat as a new message.
  A Retry opens a new attempt also while an earlier one still waits: the earlier one stays pending behind it, and is not sent once the newer one was delivered.
  An intent whose post a later attempt delivered holds back no later delivery, though it stays pending until its own back-off ends (`overtakenIntentOf`).
  The log line that ends a publisher's turn carries `stopped` and `stopped_by`, which bound the moment that it stopped; the one that begins a turn (`took the publisher hold`) carries `started`, read before it published.
  Keep batch statements off the connection reserved for hold renewal, because a long statement must not make a live publisher lose its hold.
  The listener's shorter waits stay: one hour for a role that nobody holds (`roleHolderWait`), and 12 seconds for no live session (`listenerTakeoverWindow`).

- One `worker` process at a time joins segments of a keyword index (`search index compaction`), under the lease `search-index-compaction`, which each step takes for its own transaction.
  A process that finds the lease held waits for its next poll, so no process has to stop for another to take over.
  A process that stops, in order or not, before it has sent the join to PostgreSQL leaves nothing joined.
  If it stops after that, PostgreSQL goes on with the join, and the step keeps the lease meanwhile.
  The join stands if PostgreSQL finishes it within 20 minutes, and otherwise starts again from the beginning.
  A step ends early where a concurrent index build waits for it: its own process sees that within seconds, and another `worker` process does where the step's own is gone.
  After the step's 16th minute no process ends it any more: PostgreSQL does at its `statement_timeout`, after 20 minutes, and the build gives up if its own limit comes first.
  To end a step by hand, run `envoy-dispatch end-search-index-step`, never `pg_cancel_backend`; `packages/envoy/internal/dispatch/store/README.md` says why.
  A step that still runs after 30 minutes hangs, and each `worker` process logs one WARN line that says how to end it.

- With `DISPATCH_SEARCH_INDEX_JOINS=steps` one `worker` process at a time writes the keyword indexes out of their memory (`search index write-out`), under the lease `search-index-write-out`, which each index's write-out takes for its own transaction.
  With `writes`, the default, this job ends at its start, and `search index compaction` writes them out between its steps.
  It then clears `search_items_unwritten`, the notes of the rows that were only there ([the rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases)).
  It runs beside a step of `search index compaction` and does not wait for it.
  A write-out that is cut off clears no note, and a later one writes the index out again.
  With `steps`, the step after a join that made a segment of more than 64 MB gives the old pages back in many steps of a second each, also in a process that started after that join.
  Where they do not end after 256 such steps, the process logs the warning `dispatch: a search index still has old pages of a large join after many short steps that give them back; its next step gives them back in one go, and searches and saves wait for it`.

- With `DISPATCH_SEARCH_KEYWORD_LIST=one`, one `worker` process reads the pages of `search_items` into the memory of the database's machine after each start of the database (`search pages warm-up`), under the lease `search-pages-warm`.
  It holds one connection of the shared pool while it reads.
  `duty_passes` records the pass by the time at which the database started, so a process that starts later does not repeat it.
  A process that stops before its pass has ended records nothing, and the next one begins again.
  A pass in which a read fails is not recorded either, and a process tries three times at most for one start of the database.

- GitHub budgets the App and each installation, not each Dispatch process, so the shared holds in `github_rate_limits` must apply across the fleet.
  GitHub may ban an integration that keeps sending requests while limited.
  A client also remembers the holds that it learns, to stop a call that waits for its turn, but a hold that the ledger took must end with its row: the call's own read of the ledger decides those.
  An installation's primary GraphQL points are separate from its REST budget and other installations' points; secondary limits can hold REST and GraphQL together.
  Keep installation tokens in process memory: a shared token would not increase GitHub's budget and would put live credentials in Postgres and its backups.

- <a id="github-proxy-memory"></a>Each process keeps its own GitHub proxy cache, so two processes can answer the same read differently for a while.
  Treat a repository's installation as a refreshable cache entry, because moving the App to another installation must not leave a process using the old installation indefinitely.
  Judge the shared route roster's expiry by the database's clock, so that processes whose host clocks differ agree on whether a stored answer is fresh.
  Session cookies, the sign-in state and the merge-group cancel worker's claims are judged by each host's own clock, so keep the hosts' clocks synchronized: the item on the database's clock below does not cover these three.

- A send that failed says when Dispatch first tried it and when it stopped.
  The relay writes `first_tried_at` right before its first try of an intent, so an intent that ends before that keeps none.
  A try includes looking up the session, so an intent that the look-up's answer ends, such as one for a session that does not take the mode, has a first try and no send.
  On an attempt that its intent ended failed, the API serves that time and the intent's `settled_at` as `first_tried_at` and `stopped_at` (`api/core/conversationkit/delivery_attempt_times.go`); no stored event carries either.
  The API leaves `first_tried_at` out where the reason starts with `not sent:` and no failed try was counted, whatever the row holds.

- These times, which one process writes and another compares, come from the database's clock:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the "snooze must be in the future" check, as the delivery claims' lease, the route roster's age and the GitHub rate limits are.

- The keyword fill stays on one holder, so that one process reads the load of the whole database for it, at most once a second, and pauses on that reading; with a lease per batch, each process would act on a reading of its own.
  It checks before each batch, and a batch that has started finishes.

- <a id="parent-status-repair"></a>The parent status repair reopens each closed issue of a listed project with an open descendant, and changes no links.
  A read or reopen that fails in the parent status repair, other than by a stop signal, ends the migrate run or the step-off boot with exit 1 and writes no new receipt: on Kubernetes the migrate Job's failure stops the Deployment's update (elsewhere, do not roll out after a failed run), and a failed step-off boot keeps that process from serving.
  Fix the failure and run it again.
  To restore serving with the rule disabled for the affected project, remove its key from `DISPATCH_PARENT_STATUS_RULE_PROJECTS` and run it again.
  If the open descendant of an issue that the repair could not reopen should be closed, or no longer belongs below that issue, close it or change its parent before retrying the repair.

- Use `server_build_announcements` rather than a retained bus message to establish an announced build's event support, because the bus message can expire.
  No step or plan record names the build that wrote it; a build's `announced_at`, and its latest start in `text_tree_builds`, place its window.
  Neither time identifies every writer: a process with an expired heartbeat can still serve, and a build can write during a roll before the registry agrees on its announcement.
  An announcement does not show that the roll finished, and a build that is never announced can have written too: look for it in `text_tree_builds`; a build from before that table can have no row.

- If NATS confirms at the start's own read that `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
  Provision the stream before starting Dispatch, normally by starting a shared listener on that bus.
  The metric `envoy_dispatch_nats_stream_missing` is `1` when it is missing and `0` when present, keeps its last value while NATS is down, and has no sample before the first read that could tell or while the last read that reached NATS could not, and no metric family when NATS is disabled.

**Document rooms follow the stored history in Postgres, and a message between processes is only a hint to read it.**
Yjs updates commute, so admitted appends from different processes converge once each room holds the stored rows, in whatever order the messages came.
Every process, whatever its roles, keeps a NATS connection of its own for rooms, and seals what it sends there under a key derived from `DISPATCH_SIGNING_KEY`.
A process drops a room message that none of its keys opens, or that was sealed more than a minute ahead of its own clock or behind it.
No save waits for the bus: a process publishes once the commit has returned, through a bounded queue that drops what does not fit.
A browser's edit from a room behind a compaction is usually still accepted, because the fold keeps the id of every item and all live content, so what the edit builds on is still there.

- **Edits.**
  A browser's append offers its stored rows to the other processes on the bus; an API write, a settlement, a prune, a rebuild and a history delete announce the new head and generation there.
  A room applies offered rows that follow the rows it holds at the same generation, and otherwise reads the rows it lacks from `doc_updates` and applies them as one batch, or closes the room where the stored history was replaced.
  The transaction that moves a document's head or replaces its history also writes its `doc_room_state` row.
  A prune, rebuild or history delete raises the generation once; an append keeps it.
  A removal marks the row removed, while a retirement writes its separate retirement state without the removal mark.
  Each signal leaves only after its transaction commits.
  A compaction or a snapshot, which moves neither the head nor the generation, sends no head signal.

- **Lost messages.**
  Every process rereads the stored state of its loaded rooms and room records in one statement every 10 seconds (`roomRereadInterval`): the head, the oldest row, the generation, the owner, whether the document still stands and whether its issue is open.
  It also rereads when its bus or its Postgres listener connection comes back, and when a full receiving queue dropped a signal; a dropped append makes it read that document's rows alone.
  So a room reaches a change whose every message was lost within 15 seconds of the commit, while Postgres answers; a reread that fails runs again after 250 ms, and then after pauses that double up to 2 seconds.
  Where NATS refuses a process's subscription to the room bus, the process hears no message of that kind until its next connection: its rooms follow stored changes through the reread, and the cursors of other processes are missing on its pages.
  The process then logs `envoy nats async error` at error level, with the name `dispatch-rooms` and the refused subject.
  The signal and the reread apply an issue's current state through the same admission rule; neither writes the document's editor.
  Awareness is not stored, so no reread repairs it.
  No message announces a fold of a document's rows: a fold deletes the oldest row, so a reread that finds another oldest row reads that document's charge against the limit on open documents anew.

- **The owner.**
  The `doc_room_state` row names the process that may replace the document's stored history (`owner`) and a fence that rises each time a process takes the document (`owner_fence`).
  Compaction, a prune and a rebuild check both in the transaction that writes.
  An append and a history delete check neither, and take only the room lock.
  A process takes a document that it has open, or that it is about to compact, prune or rebuild, when the row names no owner or an owner with no responder on the bus.
  It gives the document up when it no longer has it open, and at shutdown.
  A process that has lost its own bus connection cannot tell whether an owner lives, so it takes no document from one.
  With `DISPATCH_NATS_DISABLED=1` a process counts every other owner as gone, so that a restart takes over from its own earlier run.
  Run only one process on a database with that setting, and stop it before its replacement starts, because two would take each document from each other.

- **Questions to the owner.**
  An API edit's check for lost text asks what another process has not stored yet, and a rebuild asks whether the document is open.
  The question reaches the owner and each other process with a room of the document, and the asker waits for the owner alone, at most half a second (`roomQueryWait`); it uses another answer only if that comes first.
  A process that is the owner itself, or that finds no owner, asks nobody.
  An edit whose question fails is judged by the stored history and the answers that came.
  A rebuild is refused when an answer says that the document is open, when the requesting process or the owner hears through awareness a browser on another process, and when the owner does not answer and is not known to be gone.
  The requesting process looks for such a browser again once it has taken the document, since one can come meanwhile.
  The rebuild that a person starts is also refused while a process of another build serves, because that process can take no notice of the replaced history.
  An outage mark counts as such a browser for 25 seconds, in the document that it names alone.
  A browser that announced no awareness is not heard.
  The question names the ownership fence the asker read, so a late copy gives up no later ownership.

- **The Postgres channels.**
  State changes and document queries use only the room bus, and awareness is all that a room sends over Postgres, on `dispatch_doc_awareness` as described below.
  A close or reopen written by SQL alone sends no signal and reaches the rooms through their stored-state reread.

Awareness uses the bus alone while connected, except when answering another process's marked outage.
A process with no bus connection sends only on `dispatch_doc_awareness` through the shared pool and marks each message with `o`.
Every login that can connect to the database can listen and send on that channel, so each message there is sealed under the room bus's keys.
A process drops one that none of its keys opens, or that was sealed more than a minute ahead of its own clock or behind it.
While a release from before this seal runs beside a later one, neither shows the other's cursors while the bus is down.
A planned renewal of the process's NATS login cuts the connection too, for a moment, and is no outage until it has lasted 500 ms (`RoomRenewalLimit`).
Until then the process holds the states and questions it has to send, and sends them on the bus once the connection is back.
A renewal that lasts longer is an outage.
During the outage it asks again for each open room every 15 seconds, including rooms whose pages send no awareness, to renew the mark before a connected process's 25-second answer window ends.
A connected process that hears a mark sends the states and awareness queries of every room on both paths, without `o`, for 25 seconds after the last marked message.
Those replies include subsequent local cursor and presence changes and do not extend the outage window.
A page that leaves a connected process between another process's disconnection and its first mark, or shortly before or during another process's renewal of its login, can stay visible on that other process for up to 30 seconds, until its cursor expires, because that process does not hear the leave.
A page that leaves just before its own process starts such a renewal can stay visible on every other process in the same way, because the bus refuses the leave and the process does not send it again.
A receiver gives its browsers each removal in an update of its own.
ygo encodes an update again when its room does not take every entry as sent, and writes clock 0 for a browser that the room has already forgotten, which the other browsers ignore.
Each process sends its Postgres awareness one message at a time, using at most one shared-pool connection for it.
Browsers renew their states every 15 seconds, and Postgres awareness falls silent within 30 seconds after recovery.
A process numbers the states it sends (`n`), and a receiver drops one that it already heard from that sender, because a late copy could show a cursor again after its removal.
A process marks with `c` the browsers that have just come to one of its sockets.
The others then ignore a removal from the process that such a browser left, unless it names a newer state than the last one they heard from where the browser came to.
Only one message carries the browser-move mark; where that message goes on both paths, both copies carry it.
Where every copy is lost, the removal can hide the browser's cursor until its next state.
A process whose bus connection changed asks again for the readers of each room that a browser has open there.
Once it is connected again it also sends the states of its own readers, because one sent as the connection went can be lost.

The awareness relay observes each room directly because ygo's outbound lane keeps only its latest awareness blob, which can replace another client's change before it crosses processes.
Each `api` process needs its own live-view notifications and recomputation because it serves its own browser connections; sharing that work would require a cross-process cache.
Store each build's dashboard assets in Postgres so a process of another build can serve the content-hashed chunks an open tab requests during a roll or rollback.
Some test-hook calls fan out across processes because the request can reach a different process from the sockets or documents they must affect.
Split large test-hook calls across notifications because PostgreSQL's `NOTIFY` payload must be shorter than 8000 bytes.
Use a document socket upgrade's `X-Dispatch-Process` header to check which host a load-balanced connection reached.

A page answers only for its own awareness client, which the server learns from the message right after the page's sync request (`SyncStep1`); from then on the server drops every other client's state that the page sends.
Until then, `maxAwarenessClientsPerSocket` leaves room for echoes because Hocuspocus sends every client touched by an awareness update, including other readers whose presence the tab just received.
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
A process with the `api` role also refuses to start where `DISPATCH_MEANING_SLOTS` gives it more [meaning slots](/legion/dispatch/server/search/#meaning-slots) than its system pool, the larger part of its shared pool, has connections for; with that setting unset, such a process starts and logs a warning.
The [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) give the default pool sizes and the maximum connections of a process that runs all three roles.
When clients leave while their requests' statements run, a process can hold more sessions than that until those statements end ([Dropped requests](/legion/dispatch/server/dropped-requests/)).

Before scaling or rolling, size `max_connections` for every process that can hold connections at the same time.
Include surge pods, terminating pods, PostgreSQL's reserved slots and other database clients.
The [deployment component](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#gcpdispatch) defines the rollout and shutdown controls.
Increase database capacity before starting processes whose combined connection demand would exceed it.

Use direct PostgreSQL connections rather than a transaction-mode pooler.
A lease that a loop holds for a pass (`duty.Exclusive`) is a session-level advisory lock tied to one backend, while [transaction pooling](https://www.pgbouncer.org/features.html) can assign the next transaction to another backend and does not support session advisory locks or `LISTEN`.

A document's prune (`PruneAfter`) holds one connection outside every pool (`application_name=dispatch-prune <process id>`), because its two transactions share one session-level advisory lock.
The maximum connections of a process leave it out: no production path prunes, and a process runs one prune at a time.

Each process has its own queue of the writes that wait for an issue, a document or a project, and takes its turn in Postgres's line beside the other processes, so the writes of several processes on one issue do not run in the order in which they all came.
A write that has waited for 10 s keeps its place only at what is busy, in its process and in Postgres, because a place that it kept elsewhere would hold up the writes of every process.
Where it needs alone a lock that is none of an issue, a document, a project or a board, it keeps no place in Postgres at all, and tries again until nobody has that lock.
A write that waits in Postgres's line checks each second that its client is still connected, where its session has no check of its own (`client_connection_check_interval`).
So a write that ends while it waits, and whose cancel does not reach Postgres, gives back the locks that it already took once its connection closes, at most about 16 seconds later: pgx waits up to 15 seconds for the server's answer before it closes the connection.
Each lock wait that lifts the session's default statement timeout checks its client in the same way: those of the store's lock-wait helpers, and each take of the advisory-lock registry that waits.

`maxConnAge` retires reused HTTP connections so new processes receive traffic.
`maxConnAge` redistributes load rather than draining shutdown: Go's HTTP server disables keepalive reuse when `Shutdown` begins.
It does not retire a hijacked WebSocket or close an idle connection.
A client can race an idle connection's close; a proxied `POST` can then receive `502`, so a failed answer does not establish whether a write ran.

Keep `idleTimeout` above Google's [fixed 600-second backend keepalive](https://cloud.google.com/load-balancing/docs/l7-internal#timeout-keepalive-backends) for an internal Application Load Balancer.
Closing the backend connection first can race the balancer's next request and produce `502`.

Set `preStopSeconds` long enough for endpoint removal to reach the proxies and load balancers before SIGTERM stops accepting application work.
During shutdown, the original address can still answer `/metrics`; new requests to other paths receive `503 NOT_READY`.
The kubelet runs the hook before sending SIGTERM, but spends both the hook and the server's `stopGrace` inside `terminationGracePeriodSeconds`, so raise that grace period when raising the wait.
The [deployment inputs](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md) define these controls.

### Two builds at once

- **Request bodies.**
  By default Dispatch ignores a JSON body member that the route does not declare, because a newer build's page or command can reach an older build during a roll.
  Some routes refuse one instead, such as a delegated token's write and `POST /projects/{key}/results`.
  A new member needs no new route.
  But an older build ignores a member that it doesn't know, and then the write does something else than its caller asked for.
  So the server takes the member first, and a client sends it only after every replica of production takes it.
  From then on, production can't go back behind that build.
  A task attestation naming a pull request uses `PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}`, so a build without that route refuses it instead of storing it under no pull request.
  A Dispatch that serves numeric task sizes requires every consuming daemon to include `43928698342277ea5c06069c2241f43becdad700` or a later compatible build: the earlier decoder accepts only JSON strings, so a number fails its plan read.

- A client may send such a member before that when it requests no other change and a server that ignores the member changes nothing.
  The client must then require an explicit acknowledgement of that member before reporting success, even when the requested change is a no-op.
  Deploy Dispatch before the daemon when introducing attestation block identities, and enable the verification check only after both sides and the gated plans use them.
  Keep a retired request member declared and refuse it by name, so an older caller is not silently served without it.
  The status change's `include_parent` is one exception: it stays declared, and no route moves a parent for it.
  The `expected_revision` of an issue's role-holder set follows the rule on a new member: an earlier build ignores it and stores the set whatever its revision, so a client sends it only once no such build serves.
  A Rewrite must refuse undeclared instructions rather than apply the person's request without them.
  An older build therefore refuses a new instruction, so a client sends one only after every replica of production takes it.
  Deploy Dispatch before enabling clients that send plan `cancellations` or `fixes_defect`.
  A previous build can accept the write after discarding those fields.
  Retrying on a compatible process cannot recover a cancellation reason for a task the previous write removed.
  Before rolling back, disable writes that depend on these fields and keep the expanded database schema so forward redeployment can read the recorded reasons and replay answers.

  Deploy the Dispatch task Return receiver before enabling the daemon sender.
  The sender includes `return=true` on each Return and keeps the same request pending if a Dispatch replica refuses that query key.
  During rollback, keep the expanded request table so a compatible receiver can recover its original answer when it returns.

- **Routes.**
  Remove a route of `/api/v1` or `/api/v2` only when nothing calls it, in the code and in what runs: [the architecture of `packages/envoy`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md) says how to find out.
  An open page of the web app does not hold a route.
  A page loaded before the release that removes an `/api/v1` route gets `410 API_V1_ENDED` for it: it does not show what it reads there, and a write there is refused.
  A page so old that it still calls an `/api/v2` route that went gets `410 API_ROUTE_ENDED`, and does the same.
  Such a page asks for a newer build when it gets the focus, and, until it has shown the notice, when it gets this answer: at most once a minute.
  While both builds serve or the ask fails, a page that got this answer asks again each minute, ten times at most, and a later refusal starts ten more.
  Once only the new build serves, the next ask shows the notice of a newer build.
  `GET /api/v1/dashboard/builds` cannot go this way: a page of an earlier build that does not yet ask `GET /api/v2/dashboard-builds` reads it for the notice itself.
  `packages/dispatch/e2e/two-builds.multiprocess.e2e.ts` excuses the content of such a visit alone, and only in an earlier release's page.
  A no-route answer closes its connection, because kube-proxy picks a process for each connection, not for each request: a retry on the same connection would reach the same build.

- **Verified close.**
  Dispatch can still verify delivery for a task report accepted by a build that did not record GitHub IDs on reports.
  The report's repository and pull request number must match exactly one pull request attributed to its issue, and Dispatch must have observed both GitHub IDs for that pull request.
  The background refresh revisits previously checked merged pull requests to collect the IDs.
  Verified close may return `CLOSE_DELIVERY_MISSING` until that refresh reaches the pull request.
  A report from a build that checks identity at acceptance uses the IDs recorded at acceptance.
  A close holds deploy advisory keys, not deploy rows, until its commit, so an older fan-out may hold a deploy row while it waits for the issue owner.
  For a live check with no program, the close also holds the sampled program's shared key when the repository has exactly one program, because an older recorder takes only that program's exclusive key before changing a deploy's commit and time.
  Such a check has no standing pass when the repository has no program or several programs.
  An older recorder can still insert a program that has never been recorded.
  A PATCH that closes an issue holds the same keys, and so does each step of a status change for the issue that it closes.
  `PUT /api/v2/issues/{key}/state` closes all its issues in one transaction, and holds the keys of all their checks until it commits.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it, so an older server does not have to guess what the new value means.
  On a route whose query Dispatch decodes against its declaration, a new query key is reader-first too, because an older build refuses a key that the route does not declare (`400 QUERY_KEY_UNKNOWN`), unless the client answers that refusal with a read that the older build serves, as the `dispatch` command does for `reference` on a project's documents (`listProjectDocuments`).
  An older build ignores a request header that it does not know, so the agent history probe opts in with one.
  A continued issue list is an exception: one release both mints its token and reads it, so during a roll a reader whose next page reaches a process of the previous build gets `400 QUERY_KEY_UNKNOWN` and starts again from its first page.
  Issue-tree cursors with `SourceArtifact` or `BranchDigest` are minted only after every serving process reads both members.
  Once they are minted, rollback must retain that reader; a build that reads only `Source` and `Branch` cannot resume those checkpoints.

- **Socket frames.**
  A subscribe frame's `resume` must refuse members it does not understand rather than ignore them, because dropping part of a resume token can restart a view at another point.
  Only its top-level members are checked: an older build drops a new member of `revs` and resumes from the rest.
  An older build answers a new frame type or view kind `INVALID_FRAME`, and the page then reconnects only if the frame names a subscription that it holds: make the page keep that subscription and send it again after the reconnect.
  A build that no longer serves a view kind answers it `UNKNOWN_VIEW` by its name (`subscribeLive`, `internal/dispatch/api/access/live_subscriptions.go`), so that a page of an older build that still asks for it keeps its socket, and with it its events.

- **Response members.**
  A new response member must be optional to older readers, and a newer reader must tolerate its absence from an older server, so either server can answer during a roll.
  An acknowledged-only request above is an exception: an answer without the acknowledgement is its explicit refusal.
  Remove a response member only once no serving page or command needs it.

- **Posts beside the build before this one.**
  Every stored message is a comment with the same id, and triggers carry each act of the build before this one, which still reads and writes messages, from a message to its comment ([store README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md), "Every stored message is a comment with the same id").
  Nothing that either build stores is lost, since the comments keep every post.
  A process of this build serves only once the copy of the moved posts is done, whatever its roles: `envoy-dispatch migrate`, or a step-off boot before it listens, runs it after every migration as its first release pass (`moved-posts-copy`, `store.CopyMovedPosts`), and `/readyz` and `migrate wait` name `pass moved-posts-copy` until then.
  Each delete, and each attempt at an old message's own recipient, goes back to the message, so the earlier build shows no deleted text and does not run a taken command again.
  A rollback starts the earlier build and runs no down script.
  While the two serve, or after a rollback, each sees the other's posts with these costs:

  - A page of the earlier build lists an issue post twice, once from its message list and once from its comment list, until it reloads: each moved post, each post to a recipient that came through a message route, and each person's comment on an issue that names one recipient alone, with a delivery.
    It lists every other comment once, since this build's message list leaves those out (`messageListedSQL`).
    The earlier build's agents' answers view can list a moved post twice while a carried attempt is sent or queued.

  - On a page of the earlier build, Retry on the comment card of a carried issue post opens a new attempt, which waits until a process of this build holds the relay.
    Where the post was written to nobody, that Retry answers `404` and writes nothing.
    The Retry on its message card works, and so does a Retry from a page of this build.

  - A message, a broadcast copy or a comment mention that the earlier build writes while a process of this build holds the relay is sent by this build at once, under the key the earlier build gave it.
    It goes out as a comment, also where the earlier build tried it first as a message.
    A listener that took that first send drops the repeat, and the receipt says that the session holds a message (`delivered_as_message`).

  - While a process of the earlier build holds the relay, a direct post of this build, and a retry or a new mention that this build writes for a carried post, waits for its delivery until a process of this build holds the relay.
    So does a mention that an edit on the earlier build adds to a carried issue post (`PATCH /api/v1/comments/{id}`), since the earlier build relays no intent of a carried post.
    After a rollback each waits until this build serves again, and an intent that no build relays before its bound (`model.IntentBoundSQL`) is recorded `failed`, which its author can retry.
    The earlier build holds back no session's copy of a comment for a delivery that it leaves to this build, because that delivery can still fail, so the session can be shown the comment twice.
    The release before leaves these deliveries out of `envoy_dispatch_outbox_oldest_unsent_seconds`, so while a process of it holds the outbox, the gauge does not show how long one of them has waited; this build's gauge counts every pending delivery.
    The prune of the release before keeps the row of a direct or carried post in `kept_delivery_expiries` past its retention, because this build reads the row to settle the attempts that the kept copy carried.

  - The earlier build's message readers, such as its Agents page, show no post, reply, answer, edit or dismissal that this build writes.
    Each of those stays on the comment, and the earlier build shows a message as it was last written there, or as deleted.
    A reference count that the earlier build answers can include a direct post of this build, and it gives neither the post's text nor its id.
    The earlier build's event log and live socket hold a direct post of this build to the rule of every direct message.

  - Where both builds open an attempt at one old message at the same moment, the database refuses the later one, nothing of it is stored, and its caller sends it again.

  - Every route of the earlier build that takes a comment id refuses a direct post, moved or new, for every caller with `403 THREAD_FORBIDDEN`, so a read of one that reaches the earlier build fails where the same read on this build succeeds.
    That refusal of a write names no key and is not stored, so the client does not take it as final, and the same key still runs the write on this build.

  - A repeat of a message or broadcast that this build wrote answers `503 RECOVERY_UNREADABLE` on the release before and closes its connection, so that the next try can reach another process: send it again under the same key until a process of this build answers, because a new key would send the post a second time.

  - While the copy runs, a write of the earlier build to a message whose comment a batch of the copy is making waits for that batch to commit; each batch is sized to take about half a second, and a batch after a slower one is half its size ([store README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md), "Every stored message is a comment with the same id").

  - A write that Postgres aborts on a lock cycle between the two builds over one moved post answers an error and changes nothing, and its writer's retry applies it once.

  - Where a session was sent a direct post as a comment, its take that reaches only processes of the earlier build within the take's minute gets no route, so the session shows the post as a card.

  - Where a session was sent a direct post, a broadcast copy or a side question as a comment, its answer that reaches only processes of the earlier build through the client's no-route waits (1, 2 and 4 seconds) is not stored, and the plugin's write fails as any write that meets an older build fails.
    A plugin of the earlier release answers such a post at the comment reply route, which the earlier build refuses.

  - A page of the earlier build shows its update banner, unless the person dismissed it, on each `comment.*` event of a direct post and on each event type this build adds (`comment.accepted`, `comment.withdrawn`), and refetches nothing for a direct post's event, which names no issue, document or project.

  - A post that the earlier build writes, and a carried post that no pass has stated yet, resolves on this build by its owner row's read rule alone, with no author, state, project or parties on its node, until the next tick of the graph census's comment pass states its node.

  - A page of this build that reads the agents' threads with no person (`person=none`) from a process of the earlier build gets `400 INVALID_QUERY` and writes nothing; the Agents list shows its failure line, whose Retry, or the next refresh, reads again once a request reaches a process of this build.

  - A message and its comment have embedding windows of their own: the earlier build alone writes the message's, the block-index tick of either build writes the comment's, and either build's embedding queue embeds any window that waits, so the earlier build's search keeps finding its messages by meaning during the roll and after a rollback, by the text the message holds.
    The message-side windows and their copies in `meaning_vectors` stand until the release that drops the message tables, so both builds' coverage reports count them.
    A delete on either side removes the windows of both in its own transaction.

  - The earlier build reads the text of a moved post's block, by the comment's address, from what this build recorded in `comment_block_texts` alone, and refuses a quoted reply whose quote that text does not hold.
    The copy's release pass records the text of each block the copy carried before it marks the copy done, so before any process of this build serves (`docs.DrainCopiedBlockTexts`).

  - This build finds a moved post by its words alone, as it finds every comment, where the earlier build still finds it by meaning as a message, so what one search answers depends on which build serves it.
    By its words the earlier build finds the post as its comment alone, and a search there for messages alone finds none by words: the copy's release pass gives the messages' rows of `search_items` to their comments, and a trigger drops each new one.
    A post written later is found once the search items worker has taken its comment, as any comment is.
    Until the ticks have written the windows of a copied post ([Backfills](/legion/dispatch/server/backfills/)), it ranks here on its words alone.

- **Stored documents: the block schema.**

  - Stage a new element for reading before creation, so a build still serving beside its writer can preserve it: what a release reads anew, the next release creates.
    The manifest's `since`, `creatable_since` and, for issue-tree needs, `issue_tree_creatable_since` define that boundary.
    A build creates an element from the later of the store's number and the one in its own `pmdoc/schema/blocks.json` (`pmdoc.Install`), so each build holds back what it may not create yet, and a store can put a creation off but not bring it forward.
    `DISPATCH_CREATE_HELD_PLAN_FIELDS=on` opens `role`, `agent`, `model`, `fixes_defect` and `attests` of a plan task on the process that has it, from the store's number, and no other staged element (`pmdoc.CreateHeldPlanFields`).
    It is for a deployment whose open pages create the five already.
    Give it to every process of the database at once, only when no server or open page below schema version 25 is left: beside it such a page is read-only.
    It may be on while a project's Legion daemon is older than `legion-v41.0.0` and so does not read the five.
    Write the five only in projects whose daemon is `legion-v41.0.0` or later.
    An older daemon passes over them without an error: it runs the project's default steps for a task with `role` and no `steps`, and nothing reports that.
    A test seeds a staged element through the test hook `PUT /api/v1/artifacts/_test/create-staged` or `DISPATCH_TEST_CREATE_STAGED=1`, which only a test build has.
    Keep `attests`, `workspace` and issue-tree needs staged until the consuming daemon reads each; defer still-staged creation in `blocks.json` past an unrelated schema raise so that raise alone cannot enable the writer.
    In particular, creating `workspace` before every consuming daemon uses it would let an older daemon put the task in a working copy it chose itself.

  - A migration raises the store's `version` and leaves alone each other number that a running release serves: it moves no `creatable_since` or `issue_tree_creatable_since` to stage an element, nor to open its creation.
    A server reads the block types again when a change of them is announced or its listener connection comes back, and installs them at its own version.
    It closes every open document connection where what it serves changes, because an open page works by the schema that it loaded.
    So a moved number that a server of the release before serves cuts off whoever types while `envoy-dispatch migrate` runs, and a release stages a creation, or opens it, in `blocks.json` alone.
    `TestThisTreesMigrationsLeaveThePreviousReleasesDocumentConnectionsOpen` runs the previous release with an open document beside this build's migrations.
    A migration that writes a block type also runs without announcing it to the servers that still run (`quietTypeMigrations` in `store/quiet_types.go`): the release in production can be older than the previous one, and one announcement makes its servers read what every migration since has written.
    `TestTheMigrationsAfterTheReleaseBeforeAnnounceNoChangedType` is red for a new one that is not named there.

  - This build serves manifest version 26 and creates the link around a picture, an image's `link` and `linkTitle`, from that version.
    `schema_creatable`, the number that a page sends and a server registers, counts every other element that the build creates and leaves these two out (`UNCOUNTED_IMAGE_ATTRIBUTES` in `packages/contracts`), so it is 18.
    That is an exception for these two, because a page that does not know them drops the link and no text: never add an attribute whose loss costs text.
    So a page that reads a lower version, such as one of `legion-envoy-v59.3.0`, is judged by the document when it connects: it is read-only where the document holds a linked picture, and it writes in every other.
    Such a page that has a document open when its first linked picture arrives writes on until it connects again, at the latest at the next roll.
    Until then it takes the link off only where its person changes or moves the picture itself, makes the picture's paragraph a heading, also with the cursor beside the picture, or moves another block across it.
    A page of a build that reads the link and does not create it writes in every document, but a linked picture that is cut and pasted in it loses the link, until the page is loaded again.
    After a return to such a build, the open pages of this build go on writing.
    Do not return to a build that does not read the link, as `legion-envoy-v59.3.0` does not: it stores each picture's text without the link.
    A later release that creates another element makes every page that does not read that element read-only in every document, as the number does for each element but these two.
    A write keeps the link of each picture that it brings, but one that fits the size limit of a document only without the links around its pictures drops them all, and the server logs the document and the number of links.
    A process of 25 stores a linked image's text without the link, and its edits leave both attributes in the live document, so the next process of 26 that reads or writes the document writes the link again.
    Where a process of 25 replaces the whole text, the link is lost.
    A stored version declares the version its text needs, without the image's attributes, so a process of 25 reads it, such as the approved version that it compares an edit with.

  - A `plan_task`'s `fixes_defect` names the UUID of a defect report and is readable from version 24.
    Its `role`, `agent` and `model` are readable from version 25.
    Each field's `since` prevents an older build from issuing a writable document that would drop the field on an edit.
    Unless `DISPATCH_CREATE_HELD_PLAN_FIELDS` is on, this build creates none of the four, nor `attests`.
    So a page of a release that creates one of the five is read-only once no server of that release is left.
    It writes again once it is loaded again, or once a server of that release runs again.
    A later release opens the five without the setting, in one change for all processes of the database, once every consuming daemon reads them and every server and every open page reads schema version 25.
    That change sets their numbers in `blocks.json` to 26 and raises no version, since a version 27 would also create `workspace`, `pull_request`, `component` and each other element staged there.
    It takes out `DISPATCH_CREATE_HELD_PLAN_FIELDS` with `pmdoc.CreateHeldPlanFields`, their files and their tests, and names the setting in `retiredSettings`, so that `envoy-dispatch config check` still knows it where a deployment sets it.
    It also takes out what [the plan of an issue](/legion/legion/concepts/#the-plan-of-an-issue) and [a role of its own](/legion/legion/repository-guides/#a-file-that-defines-a-role-of-its-own) say of the held fields.

  - Keep an element readable while stored documents may hold it.
    A replacement or rebuild of a document refused as `DOC_NEWER_CONTENT` is refused too, because this build cannot read all of it: serve it with a compatible build.
    Each process judges its open document sockets by the live builds again every live window of the registry.
    It closes one that only they held read-only once they admit its page, which connects again by itself and is then writable.
    A page that sends no `schema_creatable` is admitted read-only: the version it presents is one it fetched, which does not say what the page itself can keep.

- **Stored documents: renderings.**
  A renderer change and a reference-grammar change are reader-first too, so an unchanged document is not versioned merely for a different rendering and a rewrite preserves references to unknown node kinds.

- **Stored documents: the document socket.**
  The document socket's creation bound makes a newer page read-only soon after a rollback where the page sends a higher `schema_creatable` than any that a live process registers.
  In production, a revoked socket attempts a `4412` (`DOC_ADMISSION_REVOKED`) close, waiting at most one second for the frame in flight; if the close frame cannot be written in that time, the peer receives none and reports `1006`.
  The provider reconnects on either code and syncs again, so that second bounds the close-frame attempt, not how long a slow peer takes to receive queued bytes or finish syncing.

- **Stored documents: the two tests of a revoked slow page.**
  The page of `TestARevokedSlowPageEndsOnACodeItReconnectsOnAndSyncsWhole` connects with a 4096-byte `SO_RCVBUF` and keeps that small receive window for good, because no later `SetReadBuffer` reopens it.
  So that test measures the revoke on the server, not by the time a stalled peer finishes draining its TCP receive window: the latter depends on the host's TCP pacing, a few kilobytes for each zero-window probe and about 200 ms between probes on a loaded runner.
  It judges which frames came after the revoke by the connection's own frame count, not by write times, so that the order of the revoke and the frames decides.
  `TestARevokeWaitsForTheMessageTheServerHasInFlight` does its database work before it waits for a stalled write, and holds that write from returning until just before the page reads (`serverSocket.holdReturn`): a stalled write can return while the page's kernel still takes bytes, and the revoke would then find no frame in flight.
  It gives the close frame the test's give-up (`CloseFrameTimeout`) instead of production's one second, because a loaded runner can take longer than that to drain the stalled frame, and the page would then read `1006`.

- **Stored documents: ygo's encoding.**
  Deploy an encoding-changing ygo upgrade with no incompatible server running: once the new writer starts, a server that cannot decode its updates is already too old for reader-first staging to protect it.
  A two-build test of already deployed encodings does not prove that upgrade safe.

- **Stored documents: the room bus and owner fence.**
  Both builds in a roll must read and write the document's room state row (`doc_room_state`) and enforce its `owner` and `owner_fence` when compacting, pruning or rebuilding.
  Each transaction that moves the head or replaces the history writes the row, and publishes on the room bus after commit.
  A room compares the history generation before applying relayed rows, so an equal version number cannot apply an edit to a replaced history.
  Readers take the head from the stored history, never from the row, and keep the bounds check of the stored versions beside the generation.
  The room writers of both builds take the lock on one key, `hashtext` of the document, so their writes exclude each other.

- Read version text only through `internal/dispatch/versions`: a delta row holds no `markdown`.
  Put each new compatibility registration in a table of its own without a foreign key to `server_processes`, as version forms and rank lock order are, because a new column or such a key would lock the registry and wait for heartbeats.
  Keep version-form metadata separate from `artifact_versions` to avoid an `ALTER TABLE` lock that queues behind older readers; a foreign key would also lock that existing table.

- **NATS.**
  Retire a stream subject only after no deployed build needs it; reconciliation cannot decide when callers are gone, so it keeps a deployed subject that its own list lacks, unless the subject captures role lanes or overlaps one of its own.
  A configuration change of the delivery durable needs a new `consumerConfigGeneration`, so an older intake that finds the durable at a takeover preserves the newer configuration instead of reverting it.
  The Legion state intake's durable carries no generation, so there an older intake does revert it; the CI intake's three durables carry none either, and no takeover changes them.
  Remove a durable that this build no longer binds only while no process holds it, as the delivery reconcile does for `delivery-jobs`: an older process that serves during a roll or after a rollback makes it again.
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

- **An event's static recipients.**
  A write records who its event reaches and marks the event, and the outbox sends a marked event to the recipients recorded for it; it chooses those of an event with no mark by its lookups as it publishes.
  With `DISPATCH_RECIPIENTS_AT_COMMIT` set to `off`, a write marks no event.
  Each build that the rollback floor lets serve knows the mark, which `legion-envoy-v81.0.0` was the first release to hold (cybermonklabs/legion#11527).
  Nothing in a running server enforces that floor: a process of a build before `legion-envoy-v81.0.0` can start and serve beside this one, and it sends a marked event by its own lookups.
  [The recipients' catch-up pass](/legion/dispatch/server/backfills/#the-recipients-catch-up-pass) records what the build before published.
  A role's row holds when the event's copy was first tried and why its last try failed.
  `outbox_role_copy_expiries` keeps those facts after the first kept copy expires.
  Dispatch stops retrying a role's copy 72 hours after its first try, except for the controller feed.
  A build before these columns ignores them and retries the copy without this limit.
  The comment about a copy that an older build may have tried says that the first try's time is not known.
  Each build refuses the other's answers cursor: this one with `409 ANSWERS_CURSOR_STALE`, the build before with `400 INVALID_QUERY`.
  A consumer then reads the whole list and replaces its items and its cursor, so requests that alternate between the builds can read the whole list again and again.
  An `after` read misses a delivery that the build before changed with no receipt or event, until the next read of the whole list.

- **Writes of the wait graph.**
  This build's write of a parent, a blocker, a plan's needs, a create, a close, a reopen or a priority locks the issue trees that it reads and changes, and holds the deployment's dependency lock shared.
  An earlier build takes that lock exclusive, so its write waits for every open graph write of this build, and this build's writes wait for it.
  Two builds that serve together therefore commit no ring of waits together, and writes on unrelated trees stop waiting for each other's dependency locks once no process of an earlier build is left.
  Keep the shared take while a build that takes the lock exclusive can still serve, a rollback included; the database functions that confirm or fence a rollout take it exclusive too.

- **Owner locks.**
  Both builds must take the same owner lock before reading an issue, document or project for a write, so each decides from the other's committed changes.
  A browser edit's append takes the document's room lock alone.
  A build that changes how it serialises an owner's writers registers a new protocol and keeps taking what the protocols still live take.
  From the rollback floor on, a write that names an issue in its path or body reads without a lock that the issue exists, and answers a missing one before it takes that issue's owner lock (`RefuseMissingIssue` and `FirstIssueRead.look` in `internal/dispatch/api`).

- **Board moves between equal neighbours.**
  Try a project's rank key without waiting while holding issue owner locks; on contention, roll back before waiting for that key, so a rank-first writer cannot complete a lock cycle.
  Lock the unnamed far-side neighbour too, because a concurrent move can rewrite the issue where the move will land.
  Write the rewritten ranks in the final write phase, so rank allocation alone does not assign a transaction id during document work or external reads.

- **Operator commands.**
  Run subcommands from an image at or above the rollback floor because they do not register and fleet admission cannot exclude an unsafe operator binary.
  The one exception is `legion-envoy-v51.1.1`, whose own `migrate` runs while that release finishes the one-time fills of an older database ([Migrations](/legion/dispatch/running-dispatch/#migrations)).
  A deployment step also needs an image that implements the subcommand.
  An older image exits 2.
  Run `census` with `--store` for the [graph-store census](/legion/dispatch/server/store-census/).
  Its no-flag form exits 2 and does not check migrations.
  Use the deployment's `backfill-files` Job only for a file move or restore.
  Run that Job separately from schema migration.
  Do not start the deployment's file-backfill Job while the rollout is on hold.
  The apply can finish under a hold before the rollout is complete.
  For a move, wait for the rollout to finish and confirm every serving process has the bucket configured.
  To turn the bucket off, stop every server and run the restore with the bucket still configured for the command ([Moving uploaded files to the bucket](/legion/dispatch/server/moving-uploaded-files/)).
  Confirm the restore Job succeeded before starting servers without the bucket setting.
  Track Job completion separately because the deployment apply can finish before the Job does.

In a same-source comparison, keep the control server unstamped: if both servers register the same commit, neither exercises paths that distinguish builds.
For native two-build evidence, join each ordinary current consumption record to its build receipt by run, component, path and SHA-256, compare the receipt's commit with the commit checked out for the run, and reject a receipt with nonempty tree status.
A receipt with `declared` set carries no tree status: trust it only from a Bazel target, whose key holds the sources that the build was made from.
Matching hashes bind the consumed bytes but do not prove their source commit or which sources the compiler read.
Bazel's fixed test stamp preserves build caching; reading the checkout's real commit into that stamp would give each commit a different cache key.
The stamp is a commit that no release has, so every row still tells this tree from each release.

A protection in the server's code, such as a generation, a hold or a lock, works fully only after builds that lack it have left, so avoid changing the guarded shape during the release that introduces it.
  For example, a build older than a loop's check of its lease generation ([Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md)) neither advances nor checks one for that loop, so while a roll from it runs, a late write of its processes, or of a process that one of them took a lease from, still commits.

A subject leaves the broker's NATS grants only when no supported Dispatch build uses it.
That covers every build that still serves, drains or recovers, also one older than the one-day window that the tests run.
The tests check the builds of that window: Dispatch N works beside the broker of each published release from the release that `.github/actions/setup-bazel/day-old-release.sh` names for N's commit up to N.
So add a subject to the broker at least a day before a Dispatch release uses it.
`packages/envoy/cmd/dispatch/twobuild_forward_repair_test.go` runs Dispatch through a broker's NATS auth callout as the Dispatch server and as the listener.
The listener is the `envoy-listener` program, of the broker's release image when the broker is a release, with the settings its deployment gives it, and it must deliver Dispatch's events to a session registered with it.
Each identity must deliver, and a publish that its grant denies must fail with a Permissions Violation that names the subject.
The repair build must itself publish an event that it writes after the earlier build stops.
`TestForwardRepairBesideAFailedBuildThatKeepsServing` serves three builds over one database beside one broker: the earlier build, a failed build whose processes keep serving, and the repair build.
The failed build must write a project after the repair build migrated.
A migration that then renames `projects.name` must fail that build's next project write, and the failed build must log the missing column as the cause.
Each of these three tests runs in a target of its own, with no shards, so a run fails when its test runs no case:
`dispatch_twobuild_forward_repair_transition_test`, `dispatch_twobuild_forward_repair_beside_failed_test` and `dispatch_twobuild_forward_repair_listener_grant_test`.
`dispatch_twobuild_previous_test` skips them.
To run them against released builds, give the targets the commits of published `legion-envoy-v*` releases:
`--repo_env=TWO_BUILDS_PREVIOUS=<commit>` for the earlier build, `--repo_env=TWO_BUILDS_BROKER=<commit>` for the broker and `--repo_env=TWO_BUILDS_FAILED=<commit>` for the failed build.
The last two pull the release's image, `ghcr.io/cybermonklabs/legion/envoy:<commit>`, for linux/amd64 (`dispatch_release_image`), and without them the tests take this tree's broker, listener and server.
The pulled image records the digest of its linux/amd64 image in `DIGEST` and the digest of the image index that the commit's tag names in `INDEX_DIGEST`.
A `TWO_BUILDS_BROKER` or `TWO_BUILDS_FAILED` that is set but empty fails the build, so a run that means to name a release never tests this tree's build instead.
For example:

```sh
commit=$(git rev-parse 'legion-envoy-v83.2.1^{commit}')
bazel test --config=ci --repo_env=TWO_BUILDS_BROKER="$commit" \
  //packages/envoy/cmd/dispatch:dispatch_twobuild_forward_repair_transition_test \
  //packages/envoy/cmd/dispatch:dispatch_twobuild_forward_repair_beside_failed_test \
  //packages/envoy/cmd/dispatch:dispatch_twobuild_forward_repair_listener_grant_test
```

## Native GitHub cost receipts

Keep opening-through-closing coverage of Dispatch's `github-native-cost-receipt/v1` receipts for the approved interval, including boundary-spanning attempts and their later prices.
Run the native-cost reader's binary directly, not through `go run`, which replaces its nonzero statuses with exit 1.
Do not treat sampled installation usage as a caller's charge or reading-only historical inputs as prospective evidence.
