---
title: CI intake
---

Dispatch reads CI copies from `ENVOY_NOTIFICATIONS` through the `dispatch-ci` durable consumer.
The consumer covers GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses and Dispatch's repair messages.
Check runs, check suites and workflow runs update Dispatch's CI record; workflow jobs are acknowledged without a record until their handler is available.
Statuses are parked as `no_handler` until a build with their handler replays them; a build that adds a handler replays the rows of its kind that an earlier build parked.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.

The record keeps one row per check suite (`ci_check_suites`) and one per attempt of a workflow run (`ci_workflow_runs`, the newest 100 attempts of a run).
A suite's or an attempt's state changes only to a state with a later GitHub `updated_at` (then a later status), whatever order the deliveries and repair answers arrive in; an attempt keeps the first `run_started_at` any message gave it.
A suite's attempts are the attempts whose own `check_suite_id` is the suite's id.

The record's reader names the gaps that keep a check name from reading as passed: a suite that a stored run names but the record does not hold (`suite_running` while no completed workflow-run attempt of it is stored, which is normal while the suite runs, else `suite_missing`), a GitHub Actions suite with no workflow run or with a hole in its attempts, a suite short of its runs, and a suite stored from a marker or gone.
A completed suite is short when the record holds fewer check runs of its newest attempt than the suite's `latest_check_runs_count`.
For attempt 1 every run of the suite counts; for a later attempt only the runs a `workflow_job` row or a `filter=latest` listing places in it.
A completion counts only when it is the newest attempt's: its `updated_at` is after that attempt's `run_started_at`, or, at the same second or with no start stored, the record stored it after that attempt and no run of that attempt started or ended after it. Otherwise the suite reads as running.
A gap of a suite touches that suite's check names and every name the record does not hold at the head.

Only one Dispatch process holds the intake lease at a time.
It creates a missing consumer but never deletes or changes an existing consumer on takeover.
Under interest retention, deleting a consumer can remove unread messages that no other consumer needs.
A change to the consumer filters is therefore an operator action that must record a gap before the consumer is replaced.

At first creation the consumer starts with new messages.
If the consumer is missing after Dispatch has recorded its position, it is recreated from the next fetched sequence, or the stream's first sequence when that is later.
A changed consumer creation time records a gap because messages could have left while the consumer was absent.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
A gap is a row of `ci_event_gaps`. It stays open until the next quiet check closes it; while it is open, each further finding extends it.
An oldest-uncommitted finding counts once, when its row opens; a changed consumer creation time or a re-created stream counts each time it is found.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age.
`envoy_dispatch_ci_intake_gap_messages_total` counts each gap as one, since its size is unknown.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

Purge `ENVOY_NOTIFICATIONS` only with `envoy-dispatch ci-purge`, using the operator's NATS credentials.
That command records ranges that may still be pending before it sends the purge request; they can include messages acknowledged out of order.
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
