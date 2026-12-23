---
title: CI intake
---

Dispatch reads CI copies from `ENVOY_NOTIFICATIONS` through the `dispatch-ci` durable consumer.
The consumer covers GitHub workflow jobs, workflow runs, check runs, check suites, commit statuses and Dispatch's repair messages.
Check runs update Dispatch's CI record; workflow jobs are acknowledged without a record until their handler is available.
Workflow runs, check suites and statuses are parked as `no_handler` until a build with their handlers replays them.
Undecodable or poison messages are parked with their payload and error and are not replayed automatically.

Only one Dispatch process holds the intake lease at a time.
It creates a missing consumer but never deletes or changes an existing consumer on takeover.
Under interest retention, deleting a consumer can remove unread messages that no other consumer needs.
A change to the consumer filters is therefore an operator action that must record a gap before the consumer is replaced.
`dispatch-ci` is declared in code as `bus.DispatchCIDurable`, and `natsgrant.DispatchReservedDurables` reserves it for Dispatch's user, which may not delete it.
The operator's held grant may delete any consumer of the stream: a census or cleanup of consumers must keep `dispatch-ci`, since its delete drops its unread copies.

At first creation the consumer starts with new messages.
If the consumer is missing after Dispatch has recorded its position, it is recreated from the next fetched sequence, or the stream's first sequence when that is later.
A changed consumer creation time records a gap because messages could have left while the consumer was absent.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
A gap is a row of `ci_event_gaps`.
A row the intake writes stays open until the next quiet check closes it; while it is open, each further finding extends it.
`envoy_dispatch_ci_intake_gap_messages_total` adds 1 for each row, at the first check after the row is written, whoever wrote it:
the intake, `envoy-dispatch ci-purge`, or an operator.
A changed consumer creation time or a re-created stream that extends an open row adds 1 again; an oldest-uncommitted finding that extends one adds nothing.
Each count logs one ERROR line naming its reason.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age;
`envoy_dispatch_ci_intake_bound` is 1 on the process that holds the intake and is bound to `dispatch-ci`.
A process that loses the hold sets all three to 0, so the largest value across Dispatch's processes is the holder's.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

`envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>` purges `ENVOY_NOTIFICATIONS` by stream sequence, not by subject, under a writer hold (`envoy-infra hold`): a purge is a rare operator act.
It removes every message below its cutoff, of every subject, CI and not:
`--seq <n>` every message before sequence `<n>`, and `--all` every message the stream holds when the command inspects it.
The stream is shared, and every other consumer of it loses those messages too:
the sessions' consumers, the retention keeper, ClickHouse's durable, Dispatch's own delivery and Legion-state durables, and any other reader of `ENVOY_NOTIFICATIONS` (`nats consumer ls ENVOY_NOTIFICATIONS` lists them all).
Before you run the command, confirm that each of them can lose the messages below the cutoff.
It is the only purge that writes gap rows.
The one other documented purge, `legacy-subjects-purge.sh` (`packages/envoy/scripts/README.md`), removes only old-form subjects of the rename, each by its literal subject, none under `dispatch-ci`'s filters.
The command connects as the deployment's operator:
it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant for the hold's phase.
Only the held phase allows the stream's stored-message get and its purge; outside a hold the command fails before it writes a gap or purges.
That command records one closed gap row, from the first CI message above `dispatch-ci`'s acknowledgement floor to the last sequence it purges, with the server's time, before it sends the purge request;
the span can include messages acknowledged out of order.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.

If the listener's CI copies are turned off while this intake runs (the listener setting `ENVOY_GITHUB_CI_COPIES` off, or its pin moved back), no gap row records the window.
When the copies are on again, insert one closed row for the window, with `<off>` and `<on>` the times the copies stopped and started:

```sql
insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
select stream_epoch, coalesce(fetched_seq, last_applied_seq) + 1, coalesce(fetched_seq, last_applied_seq) + 1, '<off>', '<on>', now()
from ci_event_positions where durable = 'dispatch-ci' and worker = 0;
```

No command reads the window's check runs and workflow runs again from GitHub, so they stay missing from Dispatch's CI record; the closed gap row records that window.
