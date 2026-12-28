---
title: CI intake
---

A Dispatch process whose roles include `worker` reads CI copies from `ENVOY_CI_COPIES` through the `dispatch-ci` durable consumer, the listener's receipt of each copy from `ENVOY_CI_RECEIPTS` through `dispatch-ci-receipts`, and Dispatch's repair messages on GitHub's lane from `ENVOY_NOTIFICATIONS` through `dispatch-ci-notifications`.
The copies cover GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses, merge groups, and pull requests that enter or leave a merge queue (`enqueued`, `dequeued`).
Check runs, check suites, workflow runs, commit statuses and workflow jobs update Dispatch's CI record; a workflow job keeps its latest state in `ci_workflow_jobs`, one row a job, never deleted.
A repair answer with no body about an object the record lacks leaves a stub row of its read facts, which the reader leaves out and the next delivery or answer with a body replaces whole ([CI repair](/legion/dispatch/server/ci-repair/)).
A build that adds a handler replays the rows of its kind that an earlier build parked as `no_handler`.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.

Each batch the intake applies, and each batch of parked rows a later build replays, marks owed the check states of every issue that holds an open pull request at a head whose served facts the batch changed, in the batch's own transaction (`check_states_owe_commit`, through `cievents.MarkOwed`).
So the check states settler reads that head's record again once the batch commits, and reads it committed;
a batch that changes nothing a reader serves marks nothing.
Four events change what every open head reads with no fact of a head, and each marks every issue that holds an open pull request owed (`cievents.MarkOpenHeadsOwed`), the first three in their own transaction:
a lane control that applies, since an activation or a suspension decides whether any head reads whole;
a gap row the intake's watch inserts or extends, or one `envoy-dispatch ci-purge` writes, since a status from before the latest gap's end reads `status_before_lane_gap`;
a loss range of the [CI repair](/legion/dispatch/server/ci-repair/) whose receipt coverage becomes proved, or that becomes unknown after it was, since a gap that a covered range holds marks no status;
and each bind of the intake, which covers a record write a build before made with no mark.
The intake applies messages while that marking runs, and the marking runs again until it commits or the hold ends.
After `envoy-dispatch ci-lane serve`, the results routes, the settler and the merge bot's gate read CI from this record instead of querying GitHub for check runs, suites or statuses,
and the dashboard's GitHub proxy answers a commit's check runs and workflow runs from it where the record knows the head and reads it whole.
Until the switch, or after `ci-lane legacy`, they keep their legacy readers.

The record keeps one row per check suite (`ci_check_suites`) and one per attempt of a workflow run (`ci_workflow_runs`, the newest 100 attempts of a run).
A suite's or an attempt's state changes only to a state with a later GitHub `updated_at` (then a later status), whatever order the deliveries and repair answers arrive in; an attempt keeps the first `run_started_at` any message gave it.
A suite's attempts are the attempts whose own `check_suite_id` is the suite's id.

The record's reader names the gaps that keep a check name from reading as passed:
a suite that runs (`suite_running`: a stored run names a suite the record does not hold and the newest attempt of it the record holds is not completed, or the record holds the suite but not completed by its newest attempt and that attempt is not stored completed;
normal while the suite runs), a suite whose completion is owed (`suite_missing`:
its newest attempt is stored completed, and a stored run names the suite while the record does not hold it, or the record holds it not completed by that attempt), a GitHub Actions suite with no workflow run or with a hole in its attempts, a suite short of its runs, and a suite stored from a marker or gone.
A hole below a suite's lowest attempt is no gap where the record holds those attempts of the same workflow run under another suite.
A completed suite is short when the record holds fewer check runs of its newest attempt than the suite's `latest_check_runs_count`.
For attempt 1 every run of the suite counts; for a later attempt only the runs a `workflow_job` row or a `filter=latest` listing places in it.
A completion counts only when it is the newest attempt's:
its `updated_at` is after that attempt's `run_started_at`, or, at the same second or with no start stored, the record stored it after that attempt and no run of that attempt started or ended after it.
Otherwise the suite reads as running.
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
A change to a consumer's filters is therefore an operator action that must record a gap before the consumer is replaced, and a census or cleanup of consumers must keep all three.
Of the CI durables, the operator's held grant keeps only the delete of a `dispatch-ci` on `ENVOY_NOTIFICATIONS`, and refuses the delete of these three.

The intake creates `dispatch-ci-notifications` to deliver every repair answer the stream holds.
If it is missing after Dispatch has recorded its position on the same stream epoch, and that position is not past the stream's last sequence, it is recreated from the next fetched sequence, or the stream's first sequence when that is later; otherwise it starts with every repair answer the stream holds.
A changed creation time of `dispatch-ci` records a gap because copies could have left while it was absent; a re-created `dispatch-ci-notifications` records none.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
A gap is a row of `ci_event_gaps`.
A row the intake writes stays open until the next quiet check closes it; while it is open, each further finding extends it.
A `ci-purge` row, a range the durable proved, an unproved tail, and a span an unattributable jump or a narrowed filter passed over each name their copies, and the rows of a stream epoch that name their copies are disjoint.
Each such finding, and each `ci-purge` gap, first takes away the copies a row of its epoch already names, and writes only the pieces left, each a row of its own; a finding whose copies the rows already name writes no row.
A range the durable proved marks as its proof the part it holds of each row the intake recorded unproved, which it cuts at the proof's ends, and a `ci-purge` row it holds whole; a `ci-purge` row keeps the range the purge wrote.
It also measures at its anchor each row of unknown extent that an age alarm of an earlier release recorded with the first copy the durable had not acknowledged (`unapplied_from`), where the proof holds that copy, also when another row names it.
A row of unknown extent (a changed consumer, a re-created stream, an age alarm) names no copy and takes none away.
The copy lane's watch reads and writes these rows while it holds its position row, and `ci-purge` takes that row before it writes, so neither misses a row the other writes.
`envoy_dispatch_ci_intake_gap_messages_total` counts each row once, at the first check after the row is written, whoever wrote it:
the intake, `envoy-dispatch ci-purge`, or an operator.
A row that names its copies adds their number, so each copy the rows name counts once; a row of unknown extent adds 1.
A changed consumer creation time or a re-created stream that extends an open row adds 1 again; an oldest-uncommitted finding that extends one adds nothing.
Each count logs one ERROR line naming its reason.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age;
`envoy_dispatch_ci_intake_bound` is 1 on the process that holds the intake and is bound to `dispatch-ci`.
A process that loses the hold sets all three to 0, so the largest value across Dispatch's processes is the holder's.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

`envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>` purges `ENVOY_CI_COPIES` by stream sequence, not by subject, under a writer hold (`envoy-infra hold`): a purge is a rare operator act.
It removes every copy below its cutoff:
`--seq <n>` every copy before sequence `<n>`, and `--all` every copy the stream holds when the command inspects it.
Take `<n>` from `ENVOY_CI_COPIES` and `dispatch-ci` (`nats stream info ENVOY_CI_COPIES`, `nats consumer info ENVOY_CI_COPIES dispatch-ci`), never from `ENVOY_NOTIFICATIONS`, whose sequences are another stream's.
Every other consumer of the copy stream loses those copies too: Dispatch's `dispatch-ci` durable, any session follower of the copies, and any other reader (`nats consumer ls ENVOY_CI_COPIES` lists them all).
The receipts of the copies it removes stay in `ENVOY_CI_RECEIPTS`, so the repair reads their objects where a covered loss range reaches them.
Before you run the command, confirm that each of those readers can lose the copies below the cutoff.
It is the only purge that writes gap rows.
The one other documented purge, `legacy-subjects-purge.sh` (`packages/envoy/scripts/README.md`), removes only old-form subjects of the rename, each by its literal subject, and no copy on `ENVOY_CI_COPIES`.
The command connects as the deployment's operator:
it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant for the hold's phase.
Only the held phase allows the stream's stored-message get and its purge; outside a hold the command fails before it writes a gap or purges.
Where a copy below the cutoff sits above `dispatch-ci`'s acknowledgement floor, the command records closed gap rows of the copies from the first such copy to the last sequence it purges that no gap row of the stream epoch names yet, with the server's time, before it sends the purge request;
the span can include messages acknowledged out of order.
Where the floor already reaches the cutoff, no copy it purges can be unread, and it purges without a gap row.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.

A window in which the listener's CI copies are off (the listener setting `ENVOY_GITHUB_CI_COPIES` off, or its pin moved back) is no gap of the stream:
the stream lost nothing, so no gap row records it, and none is written by hand.
The lane's activations and suspensions record it instead ([CI lane](/legion/dispatch/server/ci-lane/)):
suspend the lane with `envoy-dispatch ci-lane suspend` before the copies go off, and record a new activation with `envoy-dispatch ci-lane activate` once every serving replica copies again.
While suspended, and before the first activation, the record reads no head whole;
after an activation, a fact whose GitHub time is not more than 5 minutes past it holds its name, and its head, until a full backfill read covers the head ([CI backfill](/legion/dispatch/server/ci-backfill/)).
Then run the full CI backfill, not its statuses-only form, more than 10 minutes after the activation:
with the copies off, no check run or workflow copy reached Dispatch either.
