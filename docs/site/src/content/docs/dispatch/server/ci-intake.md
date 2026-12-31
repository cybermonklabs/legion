---
title: CI intake
---

A Dispatch process whose roles include `worker` reads CI copies from `ENVOY_CI_COPIES` through the `dispatch-ci` durable consumer, the listener's receipt of each copy from `ENVOY_CI_RECEIPTS` through `dispatch-ci-receipts`, and Dispatch's repair messages on GitHub's lane from `ENVOY_NOTIFICATIONS` through `dispatch-ci-notifications`.
The copies cover GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses, merge groups, and pull requests that enter or leave a merge queue (`enqueued`, `dequeued`).
Check runs, check suites, workflow runs, commit statuses and workflow jobs update Dispatch's CI record; a workflow job keeps its latest state in `ci_workflow_jobs`, one row a job, never deleted.
A build that adds a handler replays the rows of its kind that an earlier build parked as `no_handler`, and the intake replays the rows it parked as `lock_conflict` (below) the same way.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.
From its fifth delivery the intake applies a message alone, and an error of its handlers then parks it as poison, unless a handler holds the message, a handler asks for a later retry, or the error is a lock conflict.
While the stream has held a message less than an hour, the intake never parks it for a lock conflict, which is a deadlock, a serialization failure, a lock Postgres could not take, or a statement Postgres ended while the intake was still waiting for it (SQLSTATE 57014, which Postgres answers both where the `statement_timeout` in force ended the statement and where a cancel request did): it hands the message back unacknowledged, and the apply is tried again when the message is delivered again.
Once the stream has held it an hour, counted from the time the stream stored it, as the stream's age limit is, a lock conflict that ends its apply alone parks it as `lock_conflict`, and the intake acknowledges it: the parked row, not the stream, then holds it until a replay applies it.
The hour is longer than a deploy waits for the Dispatch Deployment's roll, during which two builds run side by side, so a conflict between them normally ends first.
The intake reads one error of what the handlers answer and decides by it: the first PostgreSQL error of that error's tree, skipping a 25P02, since Postgres answers 25P02 to every statement a handler runs after an error aborted its transaction.
It is a reading, not a fact Postgres gives: an error tree carries no mark of which of its errors ended the apply, so a handler that keeps a PostgreSQL error of a write it recovered from, in front of the one that ended the apply, is read by that first error.
No handler of this build keeps one.
Where a 25P02 is the only PostgreSQL error of the tree, the handler dropped the error that ended the apply, and the message is no lock conflict: applied alone it parks as poison, as it does in the release before.
A statement that ends because the intake's own context ended, at its stop, is no lock conflict.
The `dispatch-ci` durable sets no delivery limit, so a message whose apply ends under 57014 on every delivery for a reason that is no lock wait is handed back every time until the stream has held it an hour, and is then parked as `lock_conflict`; while it is handed back, it is counted by the durable's acknowledgement-pending count, not by its pending count, which counts the messages the durable has not yet delivered.
A `lock_conflict` row whose apply a lock conflict or such a statement still ends is left as it was, and rolls back the replay batch it is in each time, so it can delay the parked rows after it; it is never dropped.
The intake tries that batch again at its first fetch that comes 30 seconds or more after the try failed (`ciReplayRetryPause`), until the row applies.
An empty fetch waits at most 5 seconds (`ciFetchWait`) and a fetch that brings messages returns at once, so without that pause a try could follow a failed one within a second.
Each try runs in the intake's loop before its next fetch, so a live delivery waits for it as long as the try takes, once in 30 seconds at most.

Each batch the intake applies, and each batch of parked rows a later build replays, marks owed the check states of every issue that holds an open pull request at a head whose served facts the batch changed, in the batch's own transaction (`check_states_owe_commit`, through `cievents.MarkOwed`).
So the check states settler reads that head's record again once the batch commits, and reads it committed;
a batch that changes nothing a reader serves marks nothing.
These events need every open head read again with no fact of a head, and each marks every issue that holds an open pull request owed (`cievents.MarkOpenHeadsOwed`), all but the last in the write's own transaction:
a lane control that applies, since an activation or a suspension decides whether any head reads whole;
`ci-lane serve` and `ci-lane legacy` where they change the mode, since they decide which record the readers use;
a gap row the intake's watch inserts, or one `envoy-dispatch ci-purge` writes, since a status from before the latest gap's end reads `status_before_lane_gap`;
a loss range of the [CI repair](/legion/dispatch/server/ci-repair/) whose receipt coverage becomes proved, or that becomes unknown after it was, since a gap that a covered range holds marks no status;
and each bind of `dispatch-ci`, which covers a record write a build before made with no mark.
The intake applies messages while that marking runs, and the marking runs again until it commits, the intake stops or the hold ends.
After `envoy-dispatch ci-lane serve`, the results routes, the settler and the merge bot's gate read CI from this record instead of querying GitHub for check runs, suites or statuses,
and the dashboard's GitHub proxy answers a commit's check runs and workflow runs from it where the record knows the head and reads it whole.
Until the switch, or after `ci-lane legacy`, a suspension or a new activation, they keep their legacy readers.

The record keeps one row per check suite (`ci_check_suites`) and one per attempt of a workflow run (`ci_workflow_runs`, the newest 100 attempts of a run).
A suite's or an attempt's state changes only to a state with a later GitHub `updated_at` (then a later status), whatever order the deliveries and repair answers arrive in; an attempt keeps the first `run_started_at` any message gave it.
A suite's attempts are the attempts whose own `check_suite_id` is the suite's id.

The record's reader names these suite gaps, among others, that keep a check name from reading as passed:
a suite that runs (`suite_running`: a stored run names a suite the record does not hold and the newest attempt of it the record holds is not completed, or the record holds the suite but not completed by its newest attempt and that attempt is not stored completed;
normal while the suite runs), a suite whose completion is owed (`suite_missing`:
its newest attempt is stored completed, and a stored run names the suite while the record does not hold it, or the record holds it not completed by that attempt), a GitHub Actions suite with no workflow run or with a hole in its attempts, a suite short of its runs, and a suite stored from a marker or gone.
A hole below a suite's lowest attempt is no gap where the record holds those attempts of the same workflow run under another suite.
A completed suite is short when the record holds fewer check runs of its newest attempt than the suite's `latest_check_runs_count`.
For attempt 1 every run of the suite counts; for a later attempt only the runs a `workflow_job` row or a `filter=latest` listing places in it.
A held suite that has not completed is a gap only where it is GitHub Actions' suite, names no App, or a stored run names it:
GitHub queues a suite on every push for each other App that may write checks, and such a suite with no run is no CI result of the head.
A gap of a suite touches that suite's check names and every name the record does not hold at the head.

The record keeps the newest status of each context at a commit (`ci_commit_statuses`), in any state, `pending` included, ordered by GitHub's `created_at` and then the status id.
It keeps no creator: nothing reads one.
A newer status replaces the row whole.
Only statuses from the webhook of the listener's App reach the lane.
A status context reads as an incomplete read (`unread`, never a pass) while its last message was a marker and no later message gave a status of it at least as new as the one it holds, and, at an open pull request's current head or a merge-group head (a `merge_group` workflow run stored in the last 30 days), while the time its state is known at came before the greatest `gap_to` of the recorded lane gaps that no covered loss range holds ([CI repair](/legion/dispatch/server/ci-repair/), "What a covered range proves").
That time (`known_at`) is the latest of GitHub's `created_at` of a status the record took for the context and the start of a successful read whose answer held the context at the held status or a newer one; a message's arrival moves it nothing, so an older status, a status created before the gap and delivered after it, a failed or empty read, a read that answers an older status than the held one, and a read begun before the gap clear nothing.
It belongs to the status the record holds: a status that replaces the held one takes its own creation time, never the time a read confirmed the status it replaced.
The record keeps which status it was proved for (`known_status_created_at`, `known_status_id`) and reads `known_at` only while that is the status it holds, so a write by a Dispatch of the release before this one, which leaves those columns as they were, drops the confirmation with the status it replaced.
A known time exists only with the status it was proved for: where the pair names another status, the record drops both, so no later message, a failed read among them, can hand that time to a status no read confirmed.
A context with a receipt in a covered gap that no answer has covered yet reads `ci_copy_not_applied` instead.

The intake runs the copy, receipt and repair consumers each under a hold and a position of its own, and only one Dispatch process holds each hold at a time.
The hub's topology declares `dispatch-ci` on `ENVOY_CI_COPIES` and `dispatch-ci-receipts` on `ENVOY_CI_RECEIPTS` (`topology.Declared`), and the intake only binds them: it refuses one that is missing or whose filter is not its stream's whole subject space.
The intake creates `dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS` when it is missing, filtered to the repair subjects, and never deletes or changes any of the three on takeover.
Both dedicated streams keep a message after it is acknowledged until their age limit expires it, 12 hours on `ENVOY_CI_COPIES` and 72 hours on `ENVOY_CI_RECEIPTS`; at their size limit they refuse new messages and drop none they hold, and neither allows the delete of one message.
Where `ENVOY_NOTIFICATIONS` runs under interest retention, deleting a consumer can remove unread messages that no other consumer needs.
Never change the filter of any of the three, since the intake then refuses the consumer, and keep all three in a census or cleanup of consumers.
Of the CI durables, the operator's held grant keeps only the delete of a `dispatch-ci` on `ENVOY_NOTIFICATIONS`, and refuses the delete of these three.

The intake creates `dispatch-ci-notifications` to deliver every repair answer the stream holds.
If it is missing after Dispatch has recorded its position on the same stream epoch, it is recreated from the next fetched sequence, or the stream's first sequence when that is later.
With no recorded position, or on a stream created later than the recorded epoch, it starts with every repair answer the stream holds.
An answer of NATS whose last sequence is before the position, or whose stream was created earlier than the recorded epoch, can be an old one, and the intake settles it as [the GitHub intake](/legion/dispatch/server/background-loops/#the-github-intake) does.
For a stream with an earlier creation time, the time of the last message that the answer itself names decides, since a read of that message would answer from the stream that exists now.
While it asks again, the intake keeps its hold, because no other process knows of that answer.
Where the stream did lose messages, the intake moves its position to before the stream's first message and then creates the consumer there, unless the stored position is no longer the one it decided on.
An ERROR line names the old position and the new start.
A changed creation time of `dispatch-ci` records a gap because copies could have left while it was absent; a re-created `dispatch-ci-notifications` records none, though answers that were fetched and not yet applied are skipped.

The intake checks the copy lane for gaps at each bind and after each fetch, before it applies the batch it fetched.
It checks candidate loss spans from `dispatch-ci` deliveries against the copy stream ([CI repair](/legion/dispatch/server/ci-repair/), "What proves a loss").
It keeps the publish time of the first copy the durable has not acknowledged, where it knows it, or the server's time when the consumer is quiet (`behind_since`).
A check of `ENVOY_NOTIFICATIONS` that reads such an old answer moves no position, records no gap and marks no head, and the intake goes on.
On the two dedicated streams the intake refuses an answer that names no leader and asks again.
The watch treats an old answer from their leader as stream re-creation.
Only the check of `ENVOY_CI_COPIES` then writes a row.
A gap is a row of `ci_event_gaps`, one row for each observation:
a writer inserts a row and never changes the evidence of a stored row, and each decision is a read over the rows.
A row keeps the reason it was recorded for, and a row written before migration `20261230053321` has none.
The copy lane writes `retention_prefix` with `durable_proved` when the broker confirms that the skipped copies are absent from their stream epoch.
It records retained copies and unresolved checks as `delivery_gap_absence_unconfirmed`.
It also writes `fetched_not_applied` with `durable_proved` when the acknowledgement floor passes ledger entries for copies the lane fetched but never applied ([CI repair](/legion/dispatch/server/ci-repair/), "What proves a loss").
Other observations include a quiet tail the stream's first sequence passed (`retention_tail_unproved`), a jump this process cannot attribute (`unattributed_delivery_jump`), and a span passed by the durable's filter or delivery policy (`consumer_filter_not_the_whole_stream`).
This release writes no `metadata_prefix` or `oldest_uncommitted` row: those come from an earlier release.
The first writer to take the lane after a writer of an earlier generation held it records the span of the fetch rows that writer left, one row per stream epoch, as an observation of unknown extent, and the intake's next watch counts it (`fetch_ledger_unverified`, [CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane").
A replaced `dispatch-ci` that delivers from the stream's first copy delivers every copy stored after it was created, so its row names the copies after the fetched position up to the stream's last sequence as the check read it (`consumer_recreated`), and that span holds the lane until covered loss ranges hold it.
A replacement with no copy in that span names an empty span, which holds nothing.
A replacement that does not deliver from the stream's first copy names only the first copy after the fetched position (`consumer_recreated_unguarded`), and its extent is unknown.
A check writes no row for an observation that a stored row of the same kind and extent records with bounds at least as tight, and none for an age finding of a stored episode: the same oldest-pending time and the same first unacknowledged copy.
Every writer of a row, the intake's watch and `envoy-dispatch ci-purge`, takes the CI lane's lock first (`cievents.LockCILane`), and the intake counts after it, so no two counts name the same copy.
The watch reads the broker before it takes the lane lock.
It locks the copy position and checks the intake's duty hold (`duty_holds`) before it writes.
The hold must still belong to this process and be live by the database's clock.
The role's default `statement_timeout` bounds the wait for that lock; a watch that times out or finds the hold lost writes nothing, and the intake hands its batch back, releases the hold and tries to bind again.
At a quiet check, the intake closes the rows of the stream epoch it reads once the lane has applied every copy its durable delivered, and the rows of a stream epoch that a re-created stream replaced.
Each lane counts and closes only the rows of its own stream epochs.
The first check of the copy stream also counts the uncounted rows of an operator purge of any stream epoch, so a purge run before the intake stored its position is counted once.
`envoy_dispatch_ci_intake_gap_copies_total` counts copies of possible loss:
at the first check after rows are written, whoever wrote them (the intake, `envoy-dispatch ci-purge`, or an operator), it adds the copies a row names that no row of the same stream epoch counted before named.
It counts possible loss, not proved loss: a delivery proof says that the stream no longer holds the copies, not that no consumer applied them, and a quiet tail or a jump's span says only that the copies may have left.
`envoy_dispatch_ci_intake_gap_unknown_extent_total` adds 1 for each counted row whose copies are unknown: an age finding, a replaced consumer, an empty replacement span, a re-created stream, and the unverified span of fetch rows an earlier release left.
The two replace `envoy_dispatch_ci_intake_gap_messages_total`, which counted rows; a dashboard or monitor that read it reads the two instead.
Each counted row that adds a copy or has an unknown extent logs one ERROR line, `dispatch ci intake: messages left the stream before Dispatch read them`, with `durable`, `stream_epoch`, `reason`, `first_seq`, `last_seq`, `copies` (the copies the row added), `unknown_extent`, `proved` (whether a durable proof of the copy durable names its copies), `gap_from` and `gap_to`.
The `start_seq` field names the next sequence the intake will fetch.
The `reason` identifies the observation.
The intake logs `fetch_ledger_unverified` for an uncertain fetch epoch or fetch rows invalidated by an earlier writer.
A row another writer recorded, such as an operator purge, logs `recorded_outside_the_intake`.
A row whose copies a counted row named before logs no line.
`envoy_dispatch_ci_intake_gap_unproved_total{durable, reason}` adds each jump in `dispatch-ci`'s deliveries that this process cannot attribute, at the watch that sees it, by its reason (`unattributed_delivery_jump` or `consumer_filter_not_the_whole_stream`).
`envoy_dispatch_ci_intake_gap_unproved_open{durable, reason}` is 1 from that watch until the process gives up the intake's hold, and 0 after; a series once written stays.
Each such watch logs one ERROR line, `dispatch ci intake: a jump in the durable's deliveries this process cannot attribute`, with `durable`, `stream_epoch`, `reason`, `jumps` (the jumps that watch saw), `delivered_seq` and `delivered_consumer_seq` (the last delivery it judged).
A jump may hide copies that left the stream, so an alert on jumps reads `envoy_dispatch_ci_intake_gap_unproved_total`: the `dispatch-ci-intake-gap` alarm matches the line of lost copies above, not this one.
The span a jump passed over is recorded later, once no reader can be handed its copies, as a row that the copies counter and the line of lost copies count like any other ([CI repair](/legion/dispatch/server/ci-repair/), "What proves a loss").
The copy position records the stream epoch and the time of the last publish time an apply wrote (`last_applied_published_epoch`, `last_applied_published_bound`).
The stored publish time bounds the copies after the position only while both still match the position:
a bind, a re-created stream, a write by a Dispatch of an earlier release, and every position stored before this release leave the bound unknown until the next apply.
A row observed while the bound is unknown keeps its extent and stores the stream's creation time as its `gap_from`, and its loss range starts unknown (`publish_bound_unknown`) until an observation of the same extent gives a sound bound ([CI repair](/legion/dispatch/server/ci-repair/)).
The copy position also keeps the last delivery the lane judged (`delivered_seq`, `delivered_consumer_seq`, `delivered_at`, `delivered_epoch`, `delivered_consumer_created`) and the spans of jumps it still holds (`held_jumps`).
A writer that takes the lane after a writer of an earlier generation replaces that saved delivery with a fence start, after which the first delivery proves nothing ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane").
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age;
`envoy_dispatch_ci_intake_bound` is 1 on the process that holds the intake and is bound to `dispatch-ci`.
A process that loses the hold sets all three to 0, so the largest value across Dispatch's processes is the holder's.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

While the readers use this record, `envoy_dispatch_ci_oldest_unread_head_seconds` is the age of the oldest receipt whose message the record lacks and can still get, from the intake or from a [repair](/legion/dispatch/server/ci-repair/).
A healthy server often reads a little above 0, because every message waits a moment between its receipt and its application.
`envoy_dispatch_ci_receipts_set_aside` counts the receipts that no message and no repair will cover any more; it stops at 100,000, which means that many or more.
The age leaves them out, since one lost message would otherwise raise it for days and hide a real delay.
A receipt whose repair request is under way is in that count until its answer is applied.
Every process reads both in one read, apart from its other database samples, and serves neither once its last good read is more than 3 minutes old.
While the legacy readers answer, the age comes from the [CI reconcile](/legion/dispatch/server/ci-reconcile/) passes instead, and the count has no sample.
That same read finds which of the two applies, so without a good one the age has no sample then either.

`envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>` purges `ENVOY_CI_COPIES` by stream sequence, not by subject, under a writer hold, which no command of this build of `envoy-infra` starts: a purge is a rare operator act.
The hub refuses it, also under a hold, where the broker's `BROKER_NATS_HOLD_READ` is not `true` or the hub has a layout step.
It removes every copy below its cutoff:
`--seq <n>` every copy before sequence `<n>`, and `--all` every copy the stream holds when the command inspects it.
Take `<n>` from `ENVOY_CI_COPIES` and `dispatch-ci` (`nats stream info ENVOY_CI_COPIES`, `nats consumer info ENVOY_CI_COPIES dispatch-ci`), never from `ENVOY_NOTIFICATIONS`, whose sequences are another stream's.
Every other consumer of the copy stream loses those copies too: Dispatch's `dispatch-ci` durable, any session follower of the copies, and any other reader (`nats consumer ls ENVOY_CI_COPIES` lists them all).
The receipts of the copies it removes stay in `ENVOY_CI_RECEIPTS`, so the repair reads their objects where a covered loss range reaches them.
Before you run the command, confirm that each of those readers can lose the copies below the cutoff.
It is the only purge that writes gap rows.
The one other documented purge, `legacy-subjects-purge.sh`, removes only old-form subjects of the rename, each by its literal subject, and no copy on `ENVOY_CI_COPIES`.
The command connects as the deployment's operator:
it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant for the hold's phase.
Only the held phase allows the stream's stored-message get and its purge; outside a hold the command fails before it writes a gap or purges.
Before it inspects, the command takes the CI lane as its writer and records its writer generation ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane"); it exits 1 and inspects nothing while a writer of a later release holds the lane.
Where a copy below the cutoff sits above `dispatch-ci`'s acknowledgement floor, the command records one closed gap row (`operator_purge`), from the first such copy to the last sequence it purges, with the server's time, before it sends the purge request;
the span can include messages acknowledged out of order.
It records the row under the CI lane's lock, and first checks the live copy stream and `dispatch-ci` against its inspection.
Where either changed, it writes nothing, prints `ci-purge: the copy stream or its consumer changed since inspection; run ci-purge again to inspect and retry`, exits 1 and purges nothing.
To retry, run the command again, which inspects again: after a re-created stream, `--seq <n>` names other copies, so confirm the cutoff before you run it.
It does not read Dispatch's stored copy position for this check, since a position that lags the broker is no proof of the broker's identity.
Where a stored row of the same extent already records the gap with bounds as tight, the command writes no row and prints `ci-purge: the gap <a>..<b> is already recorded`.
Where the floor already reaches the cutoff, no copy it purges can be unread, unless the stream lost messages and its sequences went back, and it purges without a gap row.
Do not replace the stream or change `dispatch-ci` while the command runs: its final check and the purge are not atomic, so a change after the row commits leaves the row, which claims a possible loss, and purges nothing.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.

A window in which the listener's CI copies are off (the listener setting `ENVOY_GITHUB_CI_COPIES` unset, or its pin moved back) is no gap of the stream:
the stream lost nothing, so no gap row records it, and none is written by hand.
The lane's activations and suspensions record it instead ([CI lane](/legion/dispatch/server/ci-lane/)):
suspend the lane with `envoy-dispatch ci-lane suspend` before the copies go off, and record a new activation with `envoy-dispatch ci-lane activate` once every serving replica copies again.
While suspended, and before the first activation, the record reads no head whole;
after an activation, a fact whose GitHub time is not more than 5 minutes past it holds its name, and its head, until a full backfill read covers the head ([CI backfill](/legion/dispatch/server/ci-backfill/)).
Then run the full CI backfill, not its statuses-only form, more than 10 minutes after the activation:
with the copies off, no check run or workflow copy reached Dispatch either.
