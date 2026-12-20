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

At first creation the consumer starts with new messages.
If the consumer is missing after Dispatch has recorded its position, it is recreated from the next fetched sequence, or the stream's first sequence when that is later.
A changed consumer creation time records a gap because messages could have left while the consumer was absent.

The intake checks for gaps at each bind and after each fetch.
It compares the stored age of the oldest uncommitted CI message against the stream's maximum age, then advances that stored time to the oldest message still pending, or the server's time when the consumer is quiet.
The `envoy_dispatch_ci_intake_lag_messages` and `envoy_dispatch_ci_intake_oldest_pending_seconds` metrics show the pending count and oldest uncommitted age.
`envoy_dispatch_ci_intake_gap_messages_total` counts a detected gap with unknown size as one.
`envoy_dispatch_ci_intake_parked_total` counts parked messages by kind and reason, and `envoy_dispatch_ci_intake_refused_total` counts subject and duplicate refusals.
`envoy_dispatch_ci_intake_applied_total` is Dispatch's own count of applied messages.

Purge `ENVOY_NOTIFICATIONS` only with `envoy-dispatch ci-purge --token-file <file>`, which connects as the deployment's operator: it presents the operator's platform identity token from that file to the hub's auth service, which answers with the operator's grant.
That command records ranges that may still be pending before it sends the purge request; they can include messages acknowledged out of order.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.
The ordinary Dispatch NATS user cannot purge the stream or delete `dispatch-ci`.
