---
title: Background loops
---

## Notifications and timers

Do not block in a handler or callback of a process's shared PostgreSQL listener.
The goroutine that runs them also reads and pings the listener's connection, so a wait delays every notification on every channel of that listener, and a long wait holds off the ping that finds a half-open connection.

A transaction takes an event's id before it commits, so events do not become visible in the order of their ids.
A loop that follows the event log with a cursor must read only up to the safe horizon (`events.Horizon`), or it can pass an event that commits later and never read it.
The horizon is right only if each writer takes its transaction id before its insert draws the event's id, so the migration runner takes one before a transactional migration's first statement.
That takes no further id in an attempt that succeeds, because recording the version needs one anyway, but the horizon cannot use its fast path while the attempt runs; a baseline inserts no event, so its run takes none early.

GitHub does not announce a webhook that failed or never arrived, so the delivery reconcile, the architecture import and the webhook redelivery sweep keep a timer.
It does not announce its rate counters either, so the GitHub rate reading keeps one too.
A failed rate reading in a counter's last minute schedules no further reading for that reset, because retries could keep asking GitHub until the reset.
Every server with the App's private key takes its own rate readings without a lease, because each reading also reports the calls of that one process.

The delivery reconcile, architecture import and webhook redelivery sweep draw a new wait after each pass, so that the passes of two processes drift apart instead of starting together.
The period that such a timer gives its lease (`duty.LeasePeriod`) must stay shorter than each of those waits; only the test hooks that start with a pass draw a shorter one.
`duty_passes` keeps the newest period that a lease served, so a lone process could otherwise skip a pass because its own last pass served the same period.
A leased pass of such a timer counts for the period in which it came due, not the one in which it took the lease: a slow lease would otherwise mark the next period as served, and the pass due in it would be skipped.

Keep the maintenance sweep's lease name `suggestion-outcomes` while a build that runs that work under that name can serve beside it, so that both builds exclude one another.

## Work that two processes share

The suggestion outcome sweep takes no lease: each page locks the cursor row, so a second process waits and then starts from the position that the first one stored.
After its first pass, an event or a suggestion younger than its `settle` time selects nothing until a later pass, so that the sweep usually judges the writes that an agent makes close together at once; a suggestion that is selected is judged against every event of its actor, however young.
The check states settler takes a lease for each issue instead of one for the loop, so that two processes can settle different issues at once and never the same issue twice.
A `test` handoff does not wait for that settler, because Dispatch stores a `503 CHECK_STATES_UNSETTLED` under the request's `Idempotency-Key`: every retry with the key would get the refusal until the key expires.
The handoff stores no serial of the check states either, because results that the tester just recorded can still change those states.
The deploy fan-out also scans on a timer, because a pass that failed, or a deploy whose notification reached no process, would otherwise wait for the next deploy, restart or listener reconnect.
Each of its transactions skips a deploy that another process has locked, so two processes never announce a deploy to the same issue twice.
The settlement resumption stores each try in `doc_settlements_pending`, because the next pass can run in another process.
It also settles a document that nobody opens, whether or not its issue is closed, because that document's last edits would otherwise stay unsettled; a deleted document, or one that this build cannot read, stays pending.
The comment-list warm-up starts after a random wait, to spread the work of processes that one deploy starts.
The fill, the fold and the recount of the search coverage counts take one advisory lock in each transaction that writes counts, so that two processes take turns without a lease; the refresh of the issue states takes no lock.
At its start, a process moves the rows that wait in the outbox of the delivery change log, because a process that stopped between a commit and its own move leaves rows there.

## Embeddings and search

Run no backfill for embeddings: with an embedder configured, Dispatch repairs their coverage itself after a process registers.
A row that died under the configured embedder is the exception: it needs a change of its text, or an update of `embeddings` that sets its `dead` to false.
During a roll to another embedder, the vectors of the earlier one remain until its last process has stopped.
Nothing wakes the coverage loop when that process stops, so the loop looks for such vectors again every `identityRecheckInterval`.
The coverage counts are recounted on a timer as well as folded, because a write that the triggers missed leaves no delta row to fold.

With `DISPATCH_SEARCH_FILL=off`, the boot reads whether the keyword table and its cursor table each hold a row.
The read can still scan dead rows before it finds a live one, so it runs under lock and statement timeouts.
PostgreSQL reports a lock timeout of that read as SQLSTATE `55P03` and a statement timeout as `57014`, and the boot goes on after either.
If the read's own deadline passes while a statement runs, pgx closes the connection and asks PostgreSQL to cancel the statement.
The read holds `ACCESS SHARE` on its table until its transaction ends, so a `TRUNCATE` or another statement that needs `ACCESS EXCLUSIVE` waits behind it.

The keyword spec vector pass leaves an issue version whose spec is a document version without a vector to the next first sweep.
It cannot compare such a row, and a round over the same issues would otherwise take it again without end.
A build from before that pass empties the keyword table without deleting the pass's marks, so each first sweep deletes the marks of another cursor token before it takes a row.

## Documents

A document whose read or record fails in the excerpt reconciliation waits out a backoff of its own, which a new version of the document ends, so that documents that keep failing neither keep the loop busy nor hold back the documents that sort after them.
A document that cannot be loaded, or that is outside the schema, does not wait: it counts as holding no blocks, so its version is recorded with no excerpt.
While two builds serve, a newer build can store an element that an older build cannot read, so the older build leaves that document's mentions owed for a build that reads it.
For a read with stored document state, the reconciliation compares the text that it read with the stored text of the version that it lists, because an older read, such as one of an empty document, would otherwise clear that version's excerpts.
It leaves out a retired document, because such a document can hold accepted edits that no version stores.

A process reads the block schema in one repeatable-read transaction, so that it never installs half of a migration that commits during the read.
A command that parses or writes documents must install the store's block schema, as `openMigrated` does, because stored documents follow the store's types and not the ones built into the binary.

## Legion facts

The write of a page locks the cursors of the Legion facts and reads them again, because a reset that deletes them with the event log can come between the page's reads and its write.
The positions of the old log would otherwise stand above the ids that the new log gives out, and the consumer would pass over those events.
A reset that empties `events` and leaves `issue_facts_cursor` as it is goes unnoticed, so delete that table's rows too.
The lock is SHARE ROW EXCLUSIVE, because it must conflict with a reset's delete and with another page's write, and not with the read of `CursorAge`.
The moment at which a page last found two builds serving is a row too, so that a process that starts later judges its own build's records against the same moment.
The Legion facts recompute an issue after any of its events, whatever the type, because the session title that an event's actor carries can decide whether the issue has Legion phase work.

The Legion facts and filings write their changes to `delivery_changes_pending` and not to the change log, because an insert into the log holds the log's lock to its commit, and a long write of facts would make the delivery intake wait.

A missing row of the delivery change log is no proof of a lost change, because retention deletes old rows.
`delivery.CursorLost` therefore counts a missing row as a loss only when the row was younger than `ChangeRetention`, or when no read has reached the end of the log for longer than that.
A log whose newest row is below the cursor is a loss too, because the log was reset.

While two builds serve, a process leaves a project's whole-read record to a live build that wrote it after the process started, because taking the record back would make the older build rewrite the rows of the newer one.

## The Legion state intake

A Legion daemon commits each event before it publishes it, so a whole read holds every event published before the read began, unless a restore took the daemon's database back in between.
A message that is still past the next sequence after the good read it called for is therefore no event of that daemon's present history, and the intake drops it.

The daemon that a project's setting names can be redeployed into the store of the daemon that the setting named before, and its messages then carry the old store's id.
The intake cannot tell them from messages of the old daemon, so a message that it drops for that id still starts a whole read that is owed, due and held by no message; past `stateMaxWaiting`, the messages ahead of it start that read.

The intake does not retry in place a message that PostgreSQL refuses with an error of SQLSTATE class 22 or 23, because the refused data stays the same; it owes the project a whole read instead.
A message past `stateMaxWaiting` is the exception: its refusal is tried again until the intake stops.
When PostgreSQL refuses the record of a whole read, the intake records that read as failed and without its observations, so that a value that the database never takes does not hold the project's runner: the last good observations stand, and the read stays owed.
A project without a cursor row gets one before a writer works out what to store, so that the row's lock orders a whole read and a message that are handled at the same time.
A daemon of a build from before `view=observed` ignores it and answers its whole state without `stateSeq`, so the intake stores those observations and still records the read as failed and owed.

One project keeps at most `stateMaxWaiting` messages on its runner, so that one daemon that does not answer cannot fill the durable's window and stop the messages of every other project.
A message past that limit can leave a read owed even while a read is in flight, because its events can be newer than the snapshot of that read.
A message holds a project's owed read, because no recurring timer reads a daemon: without that message's redelivery, a project that goes quiet would stay stale.
A read that fails at a take-over or a settings change, or whose holder reached `stateMaxHolds`, has no holder and waits for the project's next message.
The durable sets no `MaxDeliver`, because the server could otherwise drop the message that holds a project's owed read, and the cursor would name a holder that never comes back.
Keep `stateAckWait` above `ReadRetryAfter`, the longest hand-back delay, so that the delay and not the ack wait says when that message returns, unless the hand-back is lost.
While that message holds the read, the durable's ack floor stays below it, and a take-over that creates the durable again replays every later message.
`stateMaxHolds` limits how often one message can go back for one owed read, and so how much is replayed.
The start of a whole read is stored before the daemon is called, so that a process that stops during the read does not let the next read start early.

## The GitHub intake

Messages about one pull request or one workflow run are handled one after the other, in the order of their delivery.
The handlers of a workflow run and of a merged pull request store what GitHub answers at that moment, so an older answer written last would replace a newer one.
The same GitHub delivery can reach the intake more than once, so an effect that must happen once stores the delivery's id in its own transaction.
The intake drops an event whose payload names another repository than its subject, because the listener publishes the events of a repository that its rename setting (`ENVOY_GITHUB_REPOSITORY_RENAMES`) names a second time under the former name.
For a check's results, Dispatch takes from the event of a CI-results run only which run to read, and it reads every fact of them from GitHub, so a forged event cannot make it record a result that GitHub does not hold.
The listener's CI record of a head expires, so the intake keeps the runs of a merged pull request's final head in Postgres, unless that record has overflowed or is already gone.

The intake hands an event back to NATS when its write failed and no other loop is sure to make that write, because acknowledging the event could lose it.
It hands a pull request's event back for a database failure anywhere before the write of the head row, the attribution's own reads included and the read of the shared GitHub rate limit excepted, because an outage reaches those reads first and the row would be lost all the same.
Four writes are exceptions, whose failure the intake only logs: a push's check for heads that a lost `closed` event left open, the record of a workflow run for the merge-group cancel, `last_event_at`, and the gap left by messages that the durable lost.
The worker decides on GitHub's own answers, so a missing record of an older run costs at most the cancel of that run; a missing record of the new group's own run delays the cancel of every older run, and loses it where GitHub does not list that run within `askingBound`.
After `headWriteMaxDeliveries` it acknowledges the event, because each event that goes back keeps one of the few in-flight slots (`intakeMaxAckPending`), and a few events that cannot be written would stop the intake.
An event whose envelope it must keep for the reconcile, and cannot save, goes back for up to twice that many deliveries, unless PostgreSQL refuses its values (SQLSTATE class 22 or 23).
It hands back a GitHub authority event that it can decode without a limit on the deliveries, because acknowledging one that was not applied would leave an outdated visibility decision in force.
A merge window's event that it cannot decode goes back without a limit too, until its gap is recorded.
Each take-over first marks the check states of every issue with an open pull request, because an earlier holder can have acknowledged a settlement that it could not mark.
The watch of the CI records makes the same marks each time it attaches, because it gets no record that was written while it was not attached.
A process with no GitHub App key does not run this intake and reads no settlement, so its watch also marks the issues of a record that is ready to settle.
A take-over that finds no durable and no recorded start begins at the end of the stream, so that the intake does not replay the history that the stream retains.

An intake that stops hands its waiting messages back only after its running handlers have ended, so that the next holder cannot start a pull request's next message while this process still works on the one before it.
It keeps its hold until a flush confirms that NATS has its hand-backs and acknowledgements, until its connection has closed, or until the hold is lost.
A hand-back that arrived after the next holder had recreated the durable would act on that holder's delivery of the message, and an acknowledgement that arrived late would have the next holder receive the message again.
The bus keeps no reconnect buffer, so a hand-back on a link that is reconnecting is refused, and the message comes back only after the durable's ack wait or at the next take-over.
With its link down, the intake unsubscribes instead of draining, and nats.go drops the messages that the subscription has buffered without calling the handler, so they wait for the next take-over.
An unsubscribe does not wait for a callback that is still running, so the intake seals hand-backs before deciding whether to release its hold.

## The delivery reconcile and the architecture import

The delivery reconcile refreshes the pull request heads and prunes old records of applied GitHub deliveries before it reads the delivery settings, because a deployment without those settings also compares recorded results with the heads and records deliveries.
The warning `dispatch delivery: a row names another repository that is no parent of it` needs no action when it has no `error`: another fork's pull request, a transfer, and a rename to a repository without the App leave such a row, and the reconcile leaves it where it is.
With an `error`, GitHub refused the App the repository or did not find the pull request: check the App's access, because the reconcile does not ask again until a write changes the row.

A live hold on the delivery durable does not prove that pushes arrive, because its holder can be cut off from NATS.
So the architecture import still reads each enabled source again once `syncCover` has passed since its last successful sync.
Where no live intake holds the durable, no push reaches the importer, so every pass reads each enabled source.
The intake hands back a push that it could not pass to the importer, because the source could otherwise stay unread for that long.

The attribution of merged pull requests to deploys takes the repositories in turn, so that one repository cannot fill a pass.
After a repository gives no answer, the pass asks nothing more for it, so that one unreadable repository does not use up the calls of the others.
A pull request's turn ends at the first deploy that GitHub gives no answer for, because a later deploy must not be taken for the first one that holds the merge.
The attribution needs both `recorded_at` and `deployed_at` at or after the merge, because a sender can report a `deployed_at` that is too late, and a deploy can be recorded long after it ran.
`attributionTurnCalls` allows more deploys than the one or two that a merge into the default branch usually needs, to leave room for rollbacks and several programs.
