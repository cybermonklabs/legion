---
title: CI intake
---

- GitHub queues a check suite on every push for each other App that may write checks.
  Such a suite with no run is no CI result, so it must not keep the head from reading whole.

- The CI record keeps no creator of a commit status, because nothing reads one.

- Keep all three CI consumers in a census or cleanup of consumers: `dispatch-ci` on `ENVOY_CI_COPIES`, `dispatch-ci-receipts` on `ENVOY_CI_RECEIPTS`, and `dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS`.
  Where `ENVOY_NOTIFICATIONS` runs under interest retention, deleting a consumer can remove unread messages that no other consumer needs.
  Replacing a consumer or changing its filters is therefore an operator action: record a gap in `ci_event_gaps` first.
  The ordinary Dispatch NATS user may delete none of the three, but the operator's held grant may delete any of them.

- A changed creation time of `dispatch-ci` records a gap, because copies can leave the stream while the consumer is absent.

- Read the largest value across Dispatch processes for `envoy_dispatch_ci_intake_lag_messages`, `envoy_dispatch_ci_intake_oldest_pending_seconds` and `envoy_dispatch_ci_intake_bound`: a process that loses the hold reports 0 for all three.

## Purging the CI copies

Purge `ENVOY_CI_COPIES` only with `envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>`: no other purge records the copies that Dispatch may not have read.
The file holds the operator's platform identity token.
The operator's grant allows that purge only under a writer hold, and this build of `envoy-infra` has no `hold` command to start one.

Take `<n>` from `ENVOY_CI_COPIES` and `dispatch-ci` (`nats stream info ENVOY_CI_COPIES`, `nats consumer info ENVOY_CI_COPIES dispatch-ci`), never from `ENVOY_NOTIFICATIONS`, whose sequences are another stream's.
Do not replace the stream or change `dispatch-ci` while the command runs: its recheck and purge are not atomic.

## While the copies are off

A window in which the listener's CI copies are off is no gap of the stream, because the stream lost nothing.
Write no gap row for it by hand: record it with the [CI lane controls](/legion/dispatch/server/ci-lane/#a-planned-shutdown-of-the-copies).
