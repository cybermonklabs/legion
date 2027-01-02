---
title: Background loops
---

## Notifications and timers

Do not block in a handler or callback of a process's shared PostgreSQL listener.
The goroutine that runs them also reads and pings the listener's connection, so a wait in a handler or in the callback of a new connection delays every notification on every channel of that listener, and a long wait holds off the ping that finds a half-open connection.

Each process reads every 125 ms how far the event log has come, and wakes its own readers of the log.
A notification can be lost, and every transaction that sends one takes the same lock at its commit, so a reader of the log must not depend on one.
Register a new reader of the log on the process's shared listener for `events.EventsChannel`, which that wake signals, instead of giving it a listener of its own.
The shared listener sends no `LISTEN` for that channel, because no write notifies it.
A loop that reads `search_items_queue` registers for `events.SearchQueueChannel`, which that wake also signals while the queue holds a row, so a row that waits wakes no other reader.
The builders of the missing search words of document versions ([backfills](/legion/dispatch/server/backfills/#the-search-words-of-document-versions)) register for it too, because every save of a document adds a row to that queue.
That wake follows a safe horizon that only the wake reads, so a loop that stores a cursor also asks for another pass itself while `Horizon.HeldBack` says that its own horizon is held back.
The wake also repeats with nothing new to read, for as long as an open write holds that horizon back, so a new loop that pauses after a failure must look for new work before a wake ends its pause.
A read that says whether an open write still holds the log back costs PostgreSQL several times what the plain read does, so once a write has held it back for 250 ms, the process makes it every 250 ms only.

A transaction takes an event's id before it commits, so events do not become visible in the order of their ids.
A loop that follows the event log with a cursor must move it only up to the safe horizon (`events.Horizon`), or it can pass an event that commits later and never read it.
The horizon is right only if each writer takes its transaction id before its insert draws the event's id, so the migration runner takes one before a transactional migration's first statement.
The horizon cannot use its fast path while the attempt holds that id; a baseline inserts no event, so its run takes none early.

GitHub does not announce a webhook that failed or never arrived, so the delivery reconcile, the architecture import and the webhook redelivery sweep keep a timer.
It does not announce its rate counters either, so the GitHub rate reading keeps one too.
A failed rate reading in a counter's last minute schedules no further reading for that reset, because retries could keep asking GitHub until the reset.
Every server with the App's private key, but one that runs `rooms` alone, takes its own rate readings without a lease, because each reading also reports the calls of that one process.

The delivery reconcile and webhook redelivery sweep draw a new wait after each pass, so that the passes of two processes drift apart instead of starting together.
The webhook redelivery sweep takes a lease so that several processes do not each spend the App's GitHub limit on the same listing.
A sweep that sent all the requests it may send gives the lease back and tries for it again at once, so another process can take the next pass.
That pass falls in a later period than the last one, because requests a second apart make a full pass longer than the lease's period.
The period that such a timer gives its lease (`duty.LeasePeriod`) must stay shorter than each of those waits.
`duty_passes` keeps the newest period that a lease served, so a lone process could otherwise skip a pass because its own last pass served the same period.
A leased pass of such a timer counts for the period in which it came due, not the one in which it took the lease: a slow lease would otherwise mark the next period as served, and the pass due in it would be skipped.
The passes that record their GitHub reads give `githubreads.Finish` the context from before their own deadline, so that a pass that meets its deadline still records the attempt.

Keep the maintenance sweep's lease name `suggestion-outcomes` while a build that runs that work under that name can serve beside it, so that both builds exclude one another.
Keep the repeat pass of `meaning_vectors` (`store.MarkMeaningVectorRepeats`) last in the maintenance pass, because with a full queue it takes all the time that is left of the pass's minute.
A sweep that the end of its maintenance or delivery pass cuts off, or comes before, logs one warning with its name in `sweep`, and a later pass goes on with it.
The repeat pass is the exception: it stops when less than 5 seconds of its pass are left, and then logs no warning, because a full queue can last for hours.
The gauge `envoy_dispatch_meaning_vector_repeat_queue_rows` shows the rows that still wait.
A process that stops in the middle of a pass logs no such warning.

## Work that two processes share

The suggestion outcome sweep takes no lease: each page locks the cursor row, so that a second process starts from the position that the first one stored.
After its first pass, it picks no event or suggestion that is younger than its `settle` time, so that it usually judges the writes that an agent makes close together at once.
The check states settler takes a lease for each issue instead of one for the loop, so that two processes can settle different issues at once.
A `test` handoff does not wait for that settler, because Dispatch stores a `503 CHECK_STATES_UNSETTLED` under the request's `Idempotency-Key`: every retry with the key would get the refusal until the key expires.
The handoff stores no serial of the check states either, because results that the tester just recorded can still change those states.
The tester wait notices take no lease either: a pass writes an issue's notices under the issue's owner lock, after it reads there which reports have no notice yet, and a notice's delivery intent carries the report's own dedupe id, so two processes, a restart or a pass tried again send each notice once.
Passes run about a minute apart, so a notice comes at most about a minute after the report's ten minutes have passed; a report's age comes from its own `received_at`, which each write of a report sets, an import's and an earlier build's included, and which a report that waited across the release takes back from its acceptance event or from the handoff an import converted it from.
The workflow snapshot sends that `received_at` with each attempt's report, so a daemon that reads it measures a report's age on the same clock; a snapshot from a Dispatch before that field has none, and the daemon reads no time.
Each issue waits at most five seconds for its turn at the owner lock, and the issues go in a new order each pass, so an issue whose lock another writer holds delays the others by no more and gets its notice on a later pass; the notices themselves are written under the pass's deadline of a minute.
The deploy fan-out also scans on a timer, because a pass that failed, or a deploy whose notification reached no process, would otherwise wait for the next deploy, restart or listener reconnect.
Each of its transactions skips a deploy that another process has locked, so two processes never announce a deploy to the same issue twice.
The settlement resumption stores each try in `doc_settlements_pending`, because the next pass can run in another process.
A settlement that was stopped at its time limit stores there how often that happened and when it is due again, and the resumption goes by that time.
It also settles a live, readable document that nobody opens, whether or not its issue is closed, because that document's last edits would otherwise stay unsettled.
A document with no room left under the 1,048,576 items that ygo decodes in one update stays owed, until an edit or upload through the API rebuilds the document's history without its deleted items, or the document is loaded again after compaction merged enough of them.
The passes try such a document again ten minutes after its last try, and each try logs one warning.
They wait because a try opens the document, and Dispatch refuses an edit that must rebuild the history while the document is open.
The comment-list warm-up starts after a random wait, to spread the work of processes that one deploy starts.
The publisher of the projects' delivery orders runs in the process that has the outbox's publisher hold, and starts before that process's other first steps, because each of those can take seconds and an order must come within about ten seconds of its write.
The rows in `delivery_rank_order_wakes` are the work that waits: each commit that adds one wakes it, and a new holder reads them at once.
It also looks at them every five seconds, because a notice is lost where the connection that listens for it died without an error.
It works on at most four projects at once.
It ends the read of an order after five seconds, and a project whose turn failed comes again after one second.
No process has the publisher hold while NATS cannot be reached, so the orders wait until then and the next holder publishes them.
While a server of a version before this publisher runs beside it, that server can take a project's rows and publish nothing, where the order is the one of the last event.

## Embeddings and search

With an embedder configured, Dispatch repairs the coverage of issues itself after a `worker` process registers.
A window row lost from a document, comment, message or ask comes back only once its owner is marked owed, as `rebuild-refs` marks comments, messages and asks at once, and documents as they are indexed again.
A row with text to embed that died under the configured embedder needs a new text or, once search upkeep is active, `dead = false` and `confirmed_failures = 0` set by hand in `embedding_queue`.
Then run `NOTIFY dispatch_embeddings`, because an idle queue sleeps until that notice and the change sends none.
Search upkeep is active while `select activated_at from search_upkeep_state` answers a time.
During a roll to another embedder, the vectors of the earlier one remain until no live process carries it.
Nothing wakes the coverage loop when the last such process stops, so the loop looks for such vectors again about every `identityRecheckInterval`.

With `DISPATCH_FILE_SEARCH` at `off` or `uploads`, the backlog lane of the file text extractor still reads each text that is owed, and rows left in `file_text_search_owed` do not make it run.

With `DISPATCH_SEARCH_FILL=off`, the boot reads whether the keyword table and its cursor table each hold a row.
The read can still scan dead rows before it finds a live one, so it runs under a statement timeout as well as a lock timeout.
PostgreSQL reports a lock timeout of that read as SQLSTATE `55P03` and a statement timeout as `57014`, and the boot goes on after either.
When the read's own deadline passes during the statement, pgx closes the connection and asks PostgreSQL to cancel the statement.
The read holds `ACCESS SHARE` on its table until its transaction ends, so a `TRUNCATE` or another statement that needs `ACCESS EXCLUSIVE` waits behind it.

The keyword spec vector pass leaves an issue version whose spec is a document version without a vector to the next first sweep.
It cannot compare such a row, and a round over the same issues would otherwise take it again without end.
The ERROR line `a keyword version names a spec vector that changed` names the first ten of the rows marked `version` whose spec vector is gone or changed size since the pass compared them, and counts them all; a search at a past time then matches and ranks those versions by another vector.

## Documents

In the excerpt reconciliation, a document whose read fails waits until a backoff of its own ends or it gets a new version, so that documents that keep failing neither keep the loop busy nor hold back the documents that sort after them.
A read that a block-schema install overtakes runs again under the installed schema.
A document that a block-schema install overtakes between its read and the record of its excerpts is left owed without backoff, so the next unchanged pass can record them.
So is one whose read fails, or does not match the stored text, where an install landed during the pass.
A document that cannot be loaded, or that is outside the schema, does not wait: it counts as holding no blocks, so its version is recorded with no excerpt.
While two builds serve, a newer build can store an element that an older build cannot read, so the older build leaves that document's mentions owed for a build that reads it.
For a read with stored document state, the reconciliation compares the text that it read with the stored text of the version that it lists, because an older read, such as one of an empty document, would otherwise clear that version's excerpts.
It leaves out a retired document, because such a document can hold accepted edits that no version stores.
The block index and document-window pass also leave overtaken work owed rather than treating it as a failed read.

A process reads the block schema in one repeatable-read transaction, so that it never installs half of a migration that commits during the read.
A command that parses or writes documents must install the store's block schema, as `openMigrated` does, because stored documents follow the store's types and not the ones built into the binary.

## The delivery change log

Triggers of the delivery tables log each change in `delivery_changes`, and those of `issue_facts` and `issue_filings` log theirs in `delivery_changes_pending`.
This server reads neither table, moves no row from one to the other and deletes no row of them.
It still builds the index `delivery_changes_ref` of `delivery_changes` in the background where that index is missing, and where the table is missing too, each process logs that failed build once, with SQLSTATE 42P01.
This server computes no row of `issue_facts`, `issue_filings`, `issue_facts_cursor` or `issue_facts_computed` and adds none, and the four tables stay in the schema.
A process of an earlier release can still write them during a roll.
While a process of an earlier release runs, or a rollback to its release can come, a reset of `events` must delete the rows of the four tables too, in the same transaction or after it, because the positions of the old log can stand above the ids that the new log gives out, and that process would then pass over those events.

## The Legion state intake

A Legion daemon commits each event before it publishes it, so a whole read holds every event published before the read began, restores of its database aside.
A message that is still past the next sequence after the good read it called for is therefore no event of that daemon's present history, and the intake drops it.

The daemon that a project's setting names can be redeployed into the store of the daemon that the setting named before, and its messages then carry the old store's id.
The intake cannot tell them from messages of the old daemon, so a message that it drops for that id can still start a whole read that is owed, due and held by no message.

A message on its project's runner whose changes PostgreSQL refuses with an error of SQLSTATE class 22 or 23 is not retried in place, because the refused data stays the same; the intake owes a project that it follows a whole read instead.
One past `stateMaxWaiting` that is refused so is retried until its handling ends.
When PostgreSQL refuses the record of a whole read, the intake records that read as failed and without its observations, so that a value that the database never takes does not hold the project's runner: the last good observations stand, but for the generations after a new run's boot, and the read stays owed.
A project without a cursor row gets one before a writer works out what to store, so that the row's lock orders a whole read and a message that are handled at the same time.
A daemon of a build from before `view=observed` ignores it and answers its whole state without `stateSeq`, so the intake stores the answer but counts the read as failed.

One project keeps at most `stateMaxWaiting` messages on its runner, so that one daemon that does not answer cannot fill the durable's window and stop the messages of every other project.
A message past that limit can leave a read owed even while a read is in flight, because its events can be newer than the snapshot of that read.
A message can hold a project's owed read, so that its redelivery makes the read: no recurring timer reads a daemon, and a project that goes quiet would otherwise stay stale.
The durable sets no `MaxDeliver`, because the server could otherwise drop the message that holds a project's owed read, and the cursor would name a holder that never comes back.
Keep `stateAckWait` above `ReadRetryAfter`, the longest hand-back delay, so that a hand-back that does not reach the server still brings the message back within one ack wait, and normally not before the delay ends.
While that message holds the read, the durable's ack floor stays below it, and a take-over that creates the durable again replays every later message.
`stateMaxHolds` limits how often one message can go back for one owed read, and so how much is replayed.
The start of a whole read is stored before the daemon is called, so that a process that stops during the read does not let the next read start early.

## The GitHub intake

Messages about one pull request or one workflow run are handled one after the other, in the order of their delivery.
The handler of a merged pull request can store what GitHub answers at that moment, so an older answer written last would replace a newer one.
The same GitHub delivery can reach the intake more than once, so an effect that must happen once stores the delivery's id in its own transaction.
The intake drops an event whose payload names another repository than its subject, because the listener publishes the events of a repository that its rename setting (`ENVOY_GITHUB_REPOSITORY_RENAMES`) names a second time under the former name.

An event has parts, such as the head of its pull request, its push or its change of the merge window.
The intake acknowledges an event only when each part is applied, kept or given up, because an acknowledged event does not come again.
One rule, [`fateOf`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/event_outcome.go), decides for each part that failed:

- **Given up at once:** a part that no repeat can apply.
  Its payload cannot be read, PostgreSQL cannot store one of its values (SQLSTATE class 22), or the App is not installed on the repository.

- **Kept at once:** a part that another try within minutes does not help.
  GitHub answered with its rate limit, GitHub shows no such pull request or run (the App can lack access to it for a time), the App cannot read the repository or the run, the deploy repository has no App, a merge carries no label, or an event names too little for the merge window.

- **Handed back to NATS:** a part with any other failure.
  After `headWriteMaxDeliveries` deliveries the part is kept, because each event that goes back keeps one of the few in-flight slots (`intakeMaxAckPending`), and a few events that cannot be written would stop the intake.

Two failures have special rules.
A merge group event is given up after `headWriteMaxDeliveries` deliveries, because its group is over by then.
The worker of the merge-group cancel decides on GitHub's own answers, so a missing record of an older run costs at most the cancel of that run; a missing record of the new group's own run delays the cancel of every older run, and loses it where GitHub does not list that run within `askingBound`.
A settlement goes back without a limit while the completion times of the head's older CI runs could not be read, because only its next delivery reads them.

To keep a part, the intake saves the event in `delivery_owed_envelopes` for the reconcile, or, for the merge window, a repair row for what the event names.
It writes that repair row last, so that an event that goes back leaves none behind.
The acknowledgement of such an event says `give_up` in its `envoy.durable_ack` line, because no later pass applies the event: the repair reads from GitHub what it names.
An event that it cannot keep goes back without a limit, unless PostgreSQL refuses the values of that row (SQLSTATE class 22 or 23).
A failure is only logged where other work makes the same thing again:

- the write of `last_event_at`: the next event

- the records of `issue.deployed` and of the production deploys, after the merge or the deploy run is stored: the next pass of the delivery reconcile

[`envoy_dispatch_delivery_unapplied_total`](/legion/dispatch/server/metrics/#github-events-that-were-not-applied) counts each part that is kept, given up or too old.

`delivery-authority` receives the GitHub notifications that grant or end access.
The shared consumer acknowledges its copy without doing access work after it verifies that the authority consumer covers its repository scope and stream position and that the binding matches the authority holder's live database record.
The consumers have separate delivery slots and fenced holds, so a blocked access write leaves the shared consumer free to handle later events.
While the shared consumer is responsible for an access notification, it saves the envelope for the authority holder to apply.
The holder runs saved work even when an older NATS grant prevents it from binding the dedicated consumer.
The authority intake tries to apply the access change and saves the envelope in `delivery_owed_envelopes` if the write fails.
The holder retries saved work after 10 seconds without using delivery slots or sending requests to GitHub.
When the envelope is saved, a permanently invalid or exhausted event keeps its payload and last error in a row whose `next_attempt_at` is `infinity`.
The `gave_up` outcome and its error log identify the stopped event.

If the primary save is refused, the holder records the spent budget in `delivery_authority_retry_attempts` before handing the event back to JetStream for 10 seconds.
A replacement consumer can start from the first retained notification and still uses this delivery's recorded budget.
A successful primary save or due-row reservation carries forward the spent budget and clears its marker in the same transaction.
An event that stops while the primary save is refused keeps its subject, payload, original `issued_at` and last error in its terminal marker.
The marker can be recovered even if the database commits after the holder loses its connection or the hold ends before the holder can log the result.
A retained copy of a stopped event reports the stored recovery data before acknowledging, whether a terminal marker or a stopped primary row holds it.
A replay can repeat the terminal log.
The delivery claim also prevents a repeat of an already committed effect.
When an owed row comes due, the retry worker clears it and its marker if the effect already committed.
The delivery reconcile checks all markers against applied authority receipts and clears the matching markers before it prunes their expired receipts.
A repository-scoped holder only retries saved events whose subjects match its configured repository.

The 30-attempt budget includes an inline failure once either retry record commits.
A crash or loss of the hold between the inline failure and that commit can leave the attempt unrecorded.
If both retry writes fail transiently, the intake still hands the event back below the current consumer's delivery cap.
At the cap or on a permanent refusal it logs the original payload, including `retry_record_error` if the marker write also failed.
After a failed marker write, a replacement consumer can lose the unrecorded spend or terminal disposition because its delivery count starts over.

### Rearm a stopped access event

Repair the cause in `last_error` or the terminal log first.
Use the Dispatch database owner or a role with read access to `applied_deliveries` and read and write access to both retry tables.
For a saved row with `next_attempt_at = 'infinity'`, run this statement with its delivery GUID as `$1`.
The statement returns the GUID once when it makes the row due and wakes the holder on commit.

```sql
with marker as (
    select delivery_guid from delivery_authority_retry_attempts where delivery_guid = $1 for update
), rearmed as (
    update delivery_owed_envelopes set attempts = 0, next_attempt_at = now()
    where delivery_guid = coalesce((select delivery_guid from marker), $1::text) and next_attempt_at = 'infinity'
        and not exists (select from applied_deliveries where delivery_id = $1 and effect = 'github_authority')
    returning delivery_guid
), cleared as (
    delete from delivery_authority_retry_attempts f using rearmed r where f.delivery_guid = r.delivery_guid
)
select delivery_guid, pg_notify('dispatch_delivery_authority_retry', '') from rearmed;
```

To recover an unsaved terminal event, use the original values from the give-up log or from `delivery_authority_retry_attempts`.
Find a stopped marker by `delivery_guid` and `terminal = true`.
Bind `$1` to `delivery_guid`, `$2` to `subject`, `$3` to the complete `payload`, `$4` and `$5` to its `kind` and `action`, and `$7` to the stored `last_error` or the log's `error`.
Bind `$6` as `timestamptz`, using `to_timestamp(issued_at / 1000.0)` to convert a positive Unix millisecond value or `NULL` if the time is unavailable.
This statement also handles a terminal marker beside a primary row whose save committed without a confirmation.
It returns no row if the effect already committed or the primary retry is already active without a terminal marker.

```sql
with stopped as (
    select delivery_guid, terminal from delivery_authority_retry_attempts
    where delivery_guid = $1 for update
), rearmed as (
    insert into delivery_owed_envelopes as owed
        (delivery_guid, subject, payload, kind, action, received_at, last_error, attempts, next_attempt_at)
    select coalesce((select delivery_guid from stopped), $1::text), $2, $3, $4, $5, coalesce($6::timestamptz, now()), $7, 0, now()
    where not exists (select from applied_deliveries where delivery_id = $1 and effect = 'github_authority')
    on conflict (delivery_guid) do update set attempts = 0, next_attempt_at = now()
    where owed.next_attempt_at = 'infinity' or exists (select from stopped where terminal)
    returning delivery_guid
), cleared as (
    delete from delivery_authority_retry_attempts f using rearmed r where f.delivery_guid = r.delivery_guid
)
select delivery_guid, pg_notify('dispatch_delivery_authority_retry', '') from rearmed;
```

### Rollout and scope

Provision the larger lease pool before upgrading Dispatch.
Upgrade every shared holder with `DISPATCH_AUTHORITY_ON_SHARED=1`, or `authorityOnShared: true` on Google Cloud.
This keeps the shared consumer saving access notices as the dedicated consumer starts.
For callout grants, upgrade the signers and follow [the NATS login level rollout](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#the-login-level) to enforce level 9.
Check that every hub server reports level 9 and that its client census shows no callout grants below level 9.
For static grants, install the new Dispatch grant and the protected-consumer denies on every server.
After the grant checks pass, clear the shared setting so Dispatch can use the dedicated binding for coverage.
Set the shared setting again for rollback between compatible builds.

To restrict the authority consumer to a different repository scope, keep the original scope while you enable the shared setting on every shared holder.
Pause publication of new GitHub notifications and wait for the shared and authority consumers to have zero pending and unacknowledged deliveries.
Wait for scheduled access retries in the original scope to finish.
Keep the shared setting enabled while you apply the new scope and check that `delivery-authority` is bound with that scope.
Clear the shared setting before resuming publication.
If the authority consumer disappears before you finish the drain, restore a holder that covers its recorded scope so it can replay retained notifications.

Before a further downgrade to a build without the authority consumer, pause publication of new GitHub notifications.
Wait for `delivery-authority` to have zero pending and unacknowledged deliveries, and for `delivery_owed_envelopes` to have no access rows scheduled for retry.
Keep the authority grant until both queues have drained.
Resume publication after the older build is handling access events on the shared consumer.
Keep a copy of stopped access rows before running a build that expires them.

### Consumer takeover and acknowledgements

After each take-over, the intake marks the check states of every issue with an open pull request, because a settlement can have been published while no durable existed.
It takes events meanwhile, and a marking that fails runs again until it commits, the intake stops or the hold ends.
The watch of the CI records makes the same marks each time it attaches, because it marks nothing from a record that was written while it was not attached.
A worker with no GitHub reader still watches the CI records and marks issues whose records are ready to settle.
It reads pull request webhooks from `delivery-pull-requests` on the notification stream, starting with retained events if the durable has no saved position.
It stores the pull request's IDs, head, base, state and any attribution it can determine from the event.
Name the issue in the branch or with a `Dispatch: KEY` line in the pull request body.
If Dispatch needs commit messages to decide attribution, the row remains incomplete until a later event supplies enough information or a worker with a GitHub reader checks it.
The pull request durable has its own position, so acknowledgements leave the shared delivery durable's workflow, deploy and merged delivery events available to a worker with a GitHub reader.
The pull request head replay runs under its own lease.
It leaves the saved envelope and retry schedule for work that requires a reader.
When a worker gains a GitHub reader, it uses the shared delivery durable.
The pull request durable retains its position so a worker without a reader can resume it.
The two intakes order head writes by the event's update time, and a replay of the same delivery cannot overwrite the shared intake's GitHub attribution.
A worker with an older NATS grant keeps watching the CI records and retries binding the pull request durable after logging the refusal.
The hold's row records the position after the last event that the durable's acknowledgements cover, while the durable is bound and after the intake stops, because no fence reaches a delete in NATS: one that an earlier holder sent can remove the durable of the next holder.
A take-over that finds no durable begins at that position, so that the intake handles the events published since.
The row's `token` in `duty_holds` starts with the durable's deliver subject and includes ` start=<position>` when a position is recorded.
The authority holder also appends ` scope=<repository>` or ` scope=*` for all repositories.
Compare only the first part of the token with the deliver subject.
While two builds run, a worker of an older build that takes over can still write the deliver subject alone, which erases the recorded position.
A take-over of the shared delivery durable that finds no durable and no recorded position, as in a new database or after such a write, begins at the end of the stream.
The events before that end are skipped, a GitHub authority event among them, so an outdated visibility decision can stand for up to 24 hours.
NATS can answer with an old state of the stream: a copy that sees no leader answers from what it holds, and a busy leader can answer late.
So where the stream has more than one copy, an end before the last event that was handed out moves no position by itself.
The take-over then stores nothing and deletes nothing, logs an ERROR line that names the position and that end, at most one in 30 seconds, and the next attempt asks again.
The process remembers the time of the first such answer until it has bound the durable or until the position changes.
Each later attempt reads when the stream stored one event: the last one that was handed out, or the stream's last one where the stream still ends before that.
Where that time is more than 5 seconds after the first answer, the stream lost events and gave their numbers to new ones, so the durable starts at the first event that the stream holds.
Where each answer since then was about the same stream and none named an end before the last event that was handled, the durable starts right after that event instead, so that a loss of the newest few events does not replay the rest.
An ERROR line names the position and the chosen start.
The hold's row records each start before the take-over deletes a durable or creates one.
A durable that stands with a start of its own after the recorded one is one whose delete never landed, so the next take-over creates it at the recorded start.
A stream of one copy has no copy that can be behind, so there the first such answer decides.
The 5 seconds are Dispatch's own choice: the server that stores an event and the server that answers each name their own time, so an event from before the answer can carry a later one.
They cost the events stored since a real loss where the stream passes the position within those 5 seconds: the durable then starts at the position.
The same happens where the process ends before it has chosen a start and the stream passes the position before another process looks.
No answer shows a loss that the stream had made good past the last handled event before the first old answer: the new events up to that number are then passed over.
When a recorded position precedes the stream's first retained message, the take-over records a merge-window gap because the missing events cannot be replayed.

An intake that stops hands its waiting messages back only after its running handlers have ended, so that the next holder cannot start a pull request's next message while this process still works on the one before it.
It keeps its hold until a flush confirms that NATS has its hand-backs and acknowledgements, until its connection has closed, or until the hold is lost.
A hand-back that arrived after the next holder had recreated the durable could act on that holder's delivery of the message, and an acknowledgement that arrived late would have the next holder receive the message again.
The bus keeps no reconnect buffer, so a hand-back on a link that is reconnecting is refused, and the message comes back only after the durable's ack wait or a take-over.
With its link down, the intake unsubscribes instead of draining, and nats.go drops the messages that the subscription has buffered without calling the handler, so they wait for the next take-over.
An unsubscribe does not wait for a callback that is still running, so the intake seals hand-backs before deciding whether to release its hold.

## The delivery reconcile and the architecture import

The delivery reconcile refreshes the pull request heads and prunes old records of applied GitHub deliveries before it reads the delivery settings, because a deployment without those settings also compares recorded results with the heads and records deliveries.
It also does the work of the kept pushes and settlements before that read, because neither needs the settings.
The rule of the intake says which failures give a kept event up; after any other, the event waits for a later pass, until it is 28 days old.
A pass takes the 100 events that have waited longest for their next attempt, and moves each one that stays to a later time, so that events that cannot be applied do not hold up the others.
A process with no GitHub App key whose intake runs with the read-only broker reader also runs the reconcile, but a pass there only does the work of the kept events with that reader and deletes what is too old.
The warning `dispatch delivery: a row names another repository that is no parent of it` needs no action when it has no `error`: another fork's pull request leaves such a row, and the reconcile leaves it where it is.
With an `error`, the App could not read the row's repository, the one it names or the pull request: check the App's access to both.
The reconcile checks such a row again only after a write changes it.

Each architecture worker marks sources on startup and hourly using the database clock.
It marks enabled sources not owed already that have never answered, that the release before marked by clearing `succeeded_at`, or that last answered at least 24 hours ago, but, while the push intake's hold is live, no source whose last read refused its notes at the tree it read: the release before then reads such a source only on a push, a save in Settings or a Refresh.
With no live hold (no NATS client, or an intake that stopped), no push reaches the worker, and the mark reads such a source once its last answer is 24 hours old, where the release before reads it at each pass.
Pushes, Refresh and saves that need a new import mark a source sooner.
A push makes the source due at once, also during the wait after a failed read.
A Settings save can keep a successful default-branch import when the access check confirms the imported commit, its CI checks map and dependency types are current, and the source owes no read.
When a save marks a new source, a source owed no read, or a source with a read in progress, it makes the source due 5 minutes later.
A later save keeps that time, so saves within those 5 minutes share one read.
The end of GitHub App access invalidates stored authority.
The source's next read checks current access.
A GitHub App grant (an installation created or unsuspended, new permissions accepted, or repositories added) marks the sources for their next existing read.
Adding repositories to an installation marks only the repositories named in the event.
A source whose last read GitHub refused for the App's access is read on its grant mark alone, once that refusal is 5 minutes old, so a grant that restores access is found within minutes.
Saving Settings while a read is in progress keeps its claim, prevents it from storing under the old settings, and leaves one follow-up owed 5 minutes after the save.
A Refresh never takes the source from a read that may still ask GitHub: it waits until that read ends or may ask GitHub nothing more, 2 minutes after its claim, and reads the branch head again unless that read looked the head up after the Refresh's mark.
A read still writing at that time loses its claim to the Refresh and writes nothing; the Refresh's own read writes the answer.
A read that a Refresh claims, at once or after such a wait, runs until 2 minutes after its own claim, even when the Refresh's call ends first.
A worker claims only owed reads, and a failed import keeps its mark with a retry time: 15 minutes, then 30 minutes, then each hour.
A push during a failed import waits for that retry time with no extra GitHub request.
After a push that came once the import looked up the branch head, the retry starts from the branch head.
A Refresh reads at once.
A read that GitHub did not answer keeps the listings and blobs it got and the part it failed on, and the next read, on any worker and of any build, asks GitHub for none of them again.
It keeps one commit's `.dispatch` listing, one architecture folder's listing and only the blobs they name.
Of a folder with more than 1,000 entries, it keeps the entries that every build's reads can use.
A read that a database error stopped keeps the listings and blobs it got in the same way, under its claim, so the read after the claim ends asks GitHub for none of them again.
If no push, save, grant or Refresh marked the source and no other server read it since, one retry asks first for the part that failed, and looks up the branch head only after that part answers.
Each later retry starts from the branch head, so a part GitHub keeps refusing cannot hide a branch that moved.
When GitHub does not answer the repository metadata request, the worker can still import the architecture notes and keeps the stored CI checks map.
After the notes import succeeds, an enabled source stays owed for a map retry in one hour.

Each pass deletes the consumer `delivery-jobs`, which an older build made for the job events of a deploy run, once no process holds it.
Dispatch reads the jobs of a deploy run at the event of the run's end and not at its job events, because one read then brings all of them.
Where GitHub's list is not whole, or names a job that has not ended, the event's work has failed, so the rule of the GitHub intake has the jobs read again.

The attribution of merged pull requests to deploys takes the repositories in turn, so that one repository cannot fill a pass.
After a repository gives no answer, the pass asks nothing more for it, so that one unreadable repository does not use up the calls of the others.
A pull request's turn ends at the first deploy that GitHub gives no answer for, because a later deploy must not be taken for the first one that holds the merge.
The attribution needs both `recorded_at` and `deployed_at` at or after the merge, because a sender can report a `deployed_at` that is too late, and a deploy can be recorded long after it ran.
`attributionTurnCalls` allows more deploys than the one or two that a merge into the default branch usually needs, to leave room for rollbacks and several programs.
