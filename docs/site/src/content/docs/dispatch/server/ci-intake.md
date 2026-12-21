---
title: CI intake
---

Dispatch reads CI copies from `ENVOY_NOTIFICATIONS` through the `dispatch-ci` durable consumer.
The consumer covers GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses and Dispatch's repair messages.
Check runs, check suites, workflow runs, commit statuses and workflow jobs update Dispatch's CI record; a workflow job keeps its latest state in `ci_workflow_jobs`, one row a job, never deleted.
A repair answer with no body about an object the record lacks leaves a stub row of its read facts, which the reader leaves out and the next delivery or answer with a body replaces whole ([CI repair](/legion/dispatch/server/ci-repair/)).
A build that adds a handler replays the rows of its kind that an earlier build parked as `no_handler`.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.

Each batch the intake applies, and each batch of parked rows a later build replays, marks owed the check states of every issue that holds an open pull request at a head whose served facts the batch changed, in the batch's own transaction (`check_states_owe_commit`, through `cievents.MarkOwed`).
So the check states settler reads that head's record again once the batch commits, and reads it committed; a batch that changes nothing a reader serves marks nothing.
The results routes, the settler and the merge bot's gate read CI only from this record: none of them asks GitHub for a check run, a suite or a status.

The record keeps one row per check suite (`ci_check_suites`) and one per attempt of a workflow run (`ci_workflow_runs`, the newest 100 attempts of a run).
A suite's or an attempt's state changes only to a state with a later GitHub `updated_at` (then a later status), whatever order the deliveries and repair answers arrive in; an attempt keeps the first `run_started_at` any message gave it.
A suite's attempts are the attempts whose own `check_suite_id` is the suite's id.

The record's reader names the gaps that keep a check name from reading as passed: a suite that runs (`suite_running`: a stored run names a suite the record does not hold and the newest attempt of it the record holds is not completed, or the record holds the suite but not completed by its newest attempt and that attempt is not stored completed; normal while the suite runs), a suite whose completion is owed (`suite_missing`: its newest attempt is stored completed, and a stored run names the suite while the record does not hold it, or the record holds it not completed by that attempt), a GitHub Actions suite with no workflow run or with a hole in its attempts, a suite short of its runs, and a suite stored from a marker or gone.
A hole below a suite's lowest attempt is no gap where the record holds those attempts of the same workflow run under another suite.
A completed suite is short when the record holds fewer check runs of its newest attempt than the suite's `latest_check_runs_count`.
For attempt 1 every run of the suite counts; for a later attempt only the runs a `workflow_job` row or a `filter=latest` listing places in it.
A completion counts only when it is the newest attempt's: its `updated_at` is after that attempt's `run_started_at`, or, at the same second or with no start stored, the record stored it after that attempt and no run of that attempt started or ended after it. Otherwise the suite reads as running.
A held suite that has not completed is a gap only where it is GitHub Actions' suite, names no App, or a stored run names it: GitHub queues a suite on every push for each other App that may write checks, and such a suite with no run is no CI result of the head.
A gap of a suite touches that suite's check names and every name the record does not hold at the head.

The record keeps the newest status of each context at a commit (`ci_commit_statuses`), in any state, `pending` included, ordered by GitHub's `created_at` and then the status id, with its creator: the delivery's sender, or the creator in the commit's status list; GitHub's `ghost` placeholder or none is an unknown creator.
A newer status replaces the row whole, its creator included.
Only statuses from the webhook of the listener's App reach the lane.
A status context reads as an incomplete read (`unread`, never a pass) while its last message was a marker with no later status of it, and, at an open pull request's current head or a merge-group head (a `merge_group` workflow run stored in the last 30 days), while its last message came before the greatest `gap_to` of the recorded lane gaps; any later message of the context clears that, an older status delivered again or a repair or backfill answer included.

Only one Dispatch process holds the intake lease at a time.
It creates a missing consumer but never deletes or changes an existing consumer on takeover.
Under interest retention, deleting a consumer can remove unread messages that no other consumer needs.
A change to the consumer filters is therefore an operator action that must record a gap before the consumer is replaced.
`dispatch-ci` is declared in code (`natsgrant.DispatchDurables`), and the operator's held grant may delete any consumer of the stream: a census or cleanup of consumers must keep it, since its delete drops its unread copies.

At first creation the consumer starts with new messages.
If the consumer is missing after Dispatch has recorded its position, it is recreated from the next fetched sequence, or the stream's first sequence when that is later.
A changed consumer creation time records a gap because messages could have left while the consumer was absent.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
A gap is a row of `ci_event_gaps`. A row the intake writes stays open until the next quiet check closes it; while it is open, each further finding extends it.
`envoy_dispatch_ci_intake_gap_messages_total` adds 1 for each row, at the first check after the row is written, whoever wrote it: the intake, `envoy-dispatch ci-purge`, or an operator. A changed consumer creation time or a re-created stream that extends an open row adds 1 again; an oldest-uncommitted finding that extends one adds nothing.
Each count logs one ERROR line naming its reason.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age; `envoy_dispatch_ci_intake_bound` is 1 on the process that holds the intake and is bound to `dispatch-ci`. A process that loses the hold sets all three to 0, so the largest value across Dispatch's processes is the holder's.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

To purge CI messages from `ENVOY_NOTIFICATIONS`, use `envoy-dispatch ci-purge --token-file <file>`, under a writer hold (`envoy-infra hold`): a purge is a rare operator act.
It is the only purge that writes gap rows. The one other documented purge, `legacy-subjects-purge.sh` (`packages/envoy/scripts/README.md`), removes only old-form subjects of the rename, each by its literal subject, none under `dispatch-ci`'s filters.
The command connects as the deployment's operator: it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant for the hold's phase.
Only the held phase allows the stream's stored-message get and its purge; outside a hold the command fails before it writes a gap or purges.
That command records one closed gap row, from the first CI message above `dispatch-ci`'s acknowledgement floor to the last sequence it purges, with the server's time, before it sends the purge request; the span can include messages acknowledged out of order.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.

If the listener's CI copies are turned off while this intake runs (the listener setting `ENVOY_GITHUB_CI_COPIES` off, or its pin moved back), no gap row records the window.
When the copies are on again, insert one closed row for the window, with `<off>` and `<on>` the times the copies stopped and started:

```sql
insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
select stream_epoch, coalesce(fetched_seq, last_applied_seq) + 1, coalesce(fetched_seq, last_applied_seq) + 1, '<off>', '<on>', now()
from ci_event_positions where durable = 'dispatch-ci' and worker = 0;
```

Then run the full CI backfill, not its statuses-only form: with the copies off, no check run or workflow copy reached Dispatch either.
