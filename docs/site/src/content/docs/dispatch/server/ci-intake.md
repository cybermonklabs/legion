---
title: CI intake
---

A Dispatch process whose roles include `worker` reads CI copies from `ENVOY_CI_COPIES` through the `dispatch-ci` durable consumer, the listener's receipt of each copy from `ENVOY_CI_RECEIPTS` through `dispatch-ci-receipts`, and Dispatch's repair messages on GitHub's lane from `ENVOY_NOTIFICATIONS` through `dispatch-ci-notifications`.
The copies cover GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses, merge groups, and pull requests that enter or leave a merge queue (`enqueued`, `dequeued`).
A copy holds only the members of its kind's body that the intake reads, which is the shape the intake decodes (`githubbody`'s CI copy shapes; the listener stores `githubbody.ProjectCICopy` of the body).
Check runs, check suites, workflow runs, commit statuses and workflow jobs update Dispatch's CI record; a workflow job keeps its latest state in `ci_workflow_jobs`, one row a job, never deleted.
The intake acknowledges a copy of a merge group or of a pull request's queue move and records nothing of it: only sessions that follow its subject read it, and Dispatch takes those events from `notifications.github.<owner>.<repo>.merge_group` and `.pr.<n>`.
A build that adds a handler replays the rows of its kind that an earlier build parked as `no_handler`, and the intake replays the rows it parked as `lock_conflict` (below) the same way.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.
From its fifth delivery the intake applies a message alone, and an error of its handlers then parks it as poison, unless a handler asks for a later retry or the error is a lock conflict.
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
Such a mark says that a CI fact alone set it (`check_states_owed.ci`), and the settler drops it unread where none of the issue's `before_merge` checks rests on CI.
So the check states settler reads that head's record again once the batch commits, and reads it committed;
a batch that changes nothing a reader serves marks nothing.
Lane controls and changes to `ci-lane serve` or `ci-lane legacy` mark every issue that holds an open pull request owed inside the write's transaction (`cievents.MarkOpenHeadsOwed`).
They decide which record the readers use and whether the record holds the whole result.
`envoy-dispatch ci-purge` uses the same mark when it writes a gap before purging.
Each bind of `dispatch-ci` marks open heads owed to cover earlier writes without a mark.
The intake applies messages while the bind marking runs and retries it until it commits, the intake stops or the hold ends.
When the gap watch inserts or extends a row, or the intake or command confirms a purge, that transaction marks open heads owed for stored CI only (`cievents.MarkOpenHeadsCIStateOwed`).
A status from before the latest gap's end reads `status_before_lane_gap`.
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
A status context reads as an incomplete read (`unread`, never a pass) while its last message was a marker with no later status of it, and, at an open pull request's current head or a merge-group head (a `merge_group` workflow run stored in the last 30 days), while nothing proves it since the greatest `gap_to` of the recorded lane gaps.
A newer status that comes after the gap proves it, by a delivery or by a repair or backfill answer whose read began after the gap; at an open pull request's current head each such answer that holds a status of the context proves it.
A failed answer, one with no status of the context, a marker, the same status delivered again and an older one prove nothing.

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
A check of `ENVOY_NOTIFICATIONS` that reads such an old answer moves no position, records no gap and marks no head, and the intake goes on.
On the two dedicated streams the intake refuses an answer that names no leader, and asks again.
An old answer of their leader still reads as a re-created stream there, because Dispatch's NATS user may not read their messages by number to tell the two apart.
Only the check of `ENVOY_CI_COPIES` then writes a row.
Where the stream did lose messages, the intake moves its position to before the stream's first message and then creates the consumer there, unless the stored position is no longer the one it decided on.
An ERROR line names the old position and the new start.
A changed creation time of `dispatch-ci` records a gap because copies could have left while it was absent; a re-created `dispatch-ci-notifications` records none, though answers that were fetched and not yet applied are skipped.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
The commit that applies the message of that stored time advances it too, so a message applied shortly before its maximum age is no gap at the next check.
It advances it no further than the oldest message that the intake still holds, and no further than what the check before it saw: NATS's time at that check, or the newest message of the batch while NATS has messages that it has not delivered.
It leaves the time as it is while NATS waits for a message that the intake does not hold, so in doubt the intake records a gap too many and not one too few.
A message that the intake handed back and that then reaches its maximum age is a gap at the next check, also when newer messages were applied in the meantime, and the intake then counts it as pending no longer.
A gap is a row of `ci_event_gaps`, whose `reason` says why it was written: the intake's finding (`retention_prefix`, `consumer_recreated`, `oldest_uncommitted` or `stream_recreated`), `ci_purge` for a row of `envoy-dispatch ci-purge`, or null for a row written before that column existed or by hand.
A check of `ENVOY_NOTIFICATIONS` that reads such an old answer moves no position, records no gap and marks no head, and the intake goes on.
On the two dedicated streams the intake refuses an answer that names no leader, and asks again.
An old answer of their leader still reads as a re-created stream there, because Dispatch's NATS user may not read their messages by number to tell the two apart.
Only the check of `ENVOY_CI_COPIES` then writes a row.
The intake closes a row it wrote for a lost prefix only at a quiet check that finds that the applied position has passed that prefix, or that the stream was re-created.
While a row the intake wrote is open, a lost prefix of the same stream epoch extends it if it is the newest open row of that epoch, records a lost prefix, and meets the prefix; a consumer re-creation, a re-created stream or an oldest-uncommitted finding extends the newest open row of that epoch wherever it sits; and a lost prefix the rows of that epoch already hold whole writes and changes nothing.
A prefix that left the stream before the intake read it is a finding too, less every part of it that rows of the same stream epoch already hold: an open row of a lost prefix (or an open row with no reason), or a row marked as a purge.
First, the intake records the loss of the part inside the prefix of each `ci_purge` row that the command did not mark, since those copies are gone: its purge succeeded and its mark failed, or its purge failed and the copies later left the stream unread.
It marks that part as a purge and ends it at the time of the check, when the loss became known, which moves the newest gap's end; it marks the open heads owed, though the loss counts nothing more.
A row that reaches past the prefix is split at the prefix's end: the rest stays an unmarked `ci_purge` row with the row's times and count, so the row's copies count once.
The command records the loss of the copies its purge removed by the same rule, after the purge.
The intake writes a row for each part left, and none where those rows hold the whole prefix, when no gap's end moves unless the check marked part of a `ci_purge` row; a part extends the newest open row only where that row records a lost prefix and meets the part, and otherwise is a row of its own, so no row spans messages a purge's row already holds.
A closed row the intake wrote holds no later loss: a consumer re-creation or an oldest-uncommitted finding writes a one-sequence row for the next sequence, and the loss of that message after the row closed is a new finding.
Nor does an open marker row: the loss of its sequence while it is open is a row of its own, counted once at the check that finds it.
`envoy_dispatch_ci_intake_gap_messages_total` adds 1 for each row, at the first check after the row is written, whoever wrote it:
the intake, `envoy-dispatch ci-purge`, or an operator.
A changed consumer creation time or a re-created stream that extends an open row adds 1 again; an oldest-uncommitted finding or a lost prefix that extends one adds nothing.
Each count logs one ERROR line naming its reason, and the sequence at which the intake goes on as `start_seq`.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age;
`envoy_dispatch_ci_intake_bound` is 1 on the process that holds the intake and is bound to `dispatch-ci`.
A process that loses the hold sets all three to 0, so the largest value across Dispatch's processes is the holder's.
While NATS still counts the messages that wait, for example after the consumer's leader changed, the holder's `envoy_dispatch_ci_intake_lag_messages` has no value, and the largest value is then the 0 of another process.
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
`--seq <n>` removes every copy before sequence `<n>`, capped at one past the last sequence the command reads when it inspects the stream.
`--all` removes every copy the stream holds when the command inspects it.
Take `<n>` from `ENVOY_CI_COPIES` and `dispatch-ci` (`nats stream info ENVOY_CI_COPIES`, `nats consumer info ENVOY_CI_COPIES dispatch-ci`), never from `ENVOY_NOTIFICATIONS`, whose sequences are another stream's.
Every consumer of `ENVOY_CI_COPIES` loses those copies.
The command does not purge `ENVOY_NOTIFICATIONS`.
Before you purge, list the consumers with `nats consumer ls ENVOY_CI_COPIES` and confirm that each can lose those copies.
It is the only purge that writes gap rows.
The one other documented purge, `legacy-subjects-purge.sh`, removes only old-form subjects of the rename, each by its literal subject, and no copy on `ENVOY_CI_COPIES`.
The command connects as the deployment's operator:
it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant for the hold's phase.
Only the held phase allows the stream's stored-message get and its purge; outside a hold the command fails before it writes a gap or purges.
Where a copy below the cutoff sits above `dispatch-ci`'s acknowledgement floor, the command plans one gap, from the first such copy to the last sequence it purges, with the server's time;
the span can include messages acknowledged out of order.
Before it sends the purge request, it writes closed gap rows with the reason `ci_purge` in one transaction.
That transaction, the command's transaction after the purge, and each intake check take the advisory lock of the gap rows (`LockCIGapRows`, `packages/envoy/internal/dispatch/cievents/repair_receipts.go`) before they read or write a gap row, so they write one after the other and each reads the rows the one before it committed, also before the intake has stored a position.
In that transaction it reads the stream again: where the stream was replaced, or the copies at the start of the span left it after the inspection, it writes nothing, purges nothing and exits 1, and the intake records those copies as its own finding; run the command again.
Otherwise it writes a row for each part of the span that no row of the stream epoch holds, by the intake's rule above, where a `ci_purge` row it has not marked holds its range too: a second run over the same copies writes no second row.
If the recheck finds copies that an older binary marked before a failed purge, the command reuses that row and confirms the loss after the purge succeeds.
After the purge succeeds, it records the loss of the part below the cutoff of every unmarked `ci_purge` row of that stream epoch, its own and an earlier run's, since the purge removed those copies, by the intake's rule above, in a transaction of its own under the same lock.
It marks that part as a purge, ends it at the time of its mark, marks the open heads owed, and splits a row that reaches past the cutoff as the intake splits one, so a shorter run after a failed one marks only the copies it removed, a status stored between the two runs reads as older than the gap, and the recovery of recorded purges can read the marked part before the intake has a position.
A command that fails after it writes rows leaves them unmarked and exits 1 naming the cause.
Where the floor already reaches the cutoff, or the stream holds no copy above the floor and below the cutoff, no copy it purges can be unread, unless the stream lost messages and its sequences went back, and it purges without a gap row.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.

An unmarked `ci_purge` row needs no repair by hand.
Where the purge succeeded and the mark failed, a rerun of the command with the same `--seq` marks it, and so does the intake check that finds the row's copies gone from the prefix it has not read.
Where the purge failed, the row stays unmarked while its copies are stored.
If some or all of them later leave the stream unread, the intake marks the part that left and splits off the rest, and the loss counts once, as the operator's purge, ending at the check that found it.
A later run with a lower `--seq` marks the part below its cutoff in the same way, ending it at its mark.
Do not mark a gap row by hand.
A marked row makes `uncoveredCIGaps` (`packages/envoy/internal/dispatch/delivery/ci_event_intake_gaps.go`) treat the range as already covered: if those sequences later leave the prefix of the same stream epoch, the intake writes no new gap row for that range.
`uncapturedPurgeGaps` (`packages/envoy/internal/dispatch/cievents/repair_loss.go`) also makes a marked range eligible for loss recovery once it leaves the prefix.

A window in which the listener's CI copies are off (the listener setting `ENVOY_GITHUB_CI_COPIES` unset, or its pin moved back) is no gap of the stream:
the stream lost nothing, so no gap row records it, and none is written by hand.
The lane's activations and suspensions record it instead ([CI lane](/legion/dispatch/server/ci-lane/)):
suspend the lane with `envoy-dispatch ci-lane suspend` before the copies go off, and record a new activation with `envoy-dispatch ci-lane activate` once every serving replica copies again.
The copies go on, and an activation is recorded, only from the release that [searches needs by changed commits](/legion/dispatch/server/ci-lane/#needs-by-changed-commits) on.
While suspended, and before the first activation, the record reads no head whole;
after an activation, a fact whose GitHub time is not more than 5 minutes past it holds its name, and its head, until a full backfill read covers the head ([CI backfill](/legion/dispatch/server/ci-backfill/)).
Then run the full CI backfill, not its statuses-only form, more than 10 minutes after the activation:
with the copies off, no check run or workflow copy reached Dispatch either.
