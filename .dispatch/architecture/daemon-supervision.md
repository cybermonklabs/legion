---
title: Process supervision and runtimes
parent: daemon
depends_on: [daemon-identity]
paths: [packages/daemon/internal/runtime, packages/daemon/internal/supervise, packages/daemon/internal/wakepace, packages/daemon/internal/stream, packages/daemon/internal/shim, packages/daemon/internal/shimwire]
---

## Wake pacing

The daemon paces launches, plugin refreshes and architects' catch-ups through one `wakepace.Pacer` and one limiter.
Each wake waits in one of two queues.
The first holds wakes for roles with an Envoy message waiting, relaunches after a charged death and the merger's start after the owner's sign-off.
The second holds every other paced wake.
While both queues wait, the first takes three consecutive turns and the second takes the fourth.
An issue's numeric priority gives no wake a preference.
The pacing changes no rate or burst.

A first-queue wake runs within `k + 2 + floor(k/3)` turns of its latest entry into that queue.
Count from its join, a later message or sign-off mark, or the return of a kept place.
The bound holds while the wake stays in that queue until its let-out.
`k` counts first-queue let-outs ahead of it during that interval, including returned kept places.
An older kept place can delay a newer one.

`Place.JoinedAt` and `Let.Turns` refer to the original join.
`Place.Estimate` applies the queue share rule to the current queues.

When the controller or operator suspends or stops a waiting launch, its machine keeps the launch's queue position.
It saves the queue, join sequence, original join time and original join turn.
After a resume, retry or fresh session, the claim's next launch returns before later joins of that queue.
A kept first-queue position survives the clearing of a charged death.
A current first-queue reason, including sign-off, promotes a kept second-queue position.
A let-out that wins the race with the suspension or stop spends the position.

The kept place is memory-only and ends at the claim's next let-out or ready agent.
After a daemon restart, boot restores the existing owed-work order instead.

The pacing reads no rank.
Where shared effective delivery rank orders a queue, the saved sequence orders only launches of equal rank in that queue.
A launch of higher effective delivery rank goes first there.

`WakeRanFields` records `queue`, `turnsWaited` and `letOutAt` for each paced release.
A first-queue release also names its current `reason` (`sign-off`, `message` or `death`) when one stands.
A restored first-queue position whose old reason cleared names none.
A supervisor release also records `joinedAt`, the original join time.
A restored launch also records `keptPlace`.
The wait fields are `dueAtJoin`, `passedBy`, `leftAhead`, `laterThanDue` and `turnLate`.
A message warning names `lateForMessage`.
A catch-up records `letOutAt` but no `joinedAt`, because its notice records no join.

An operator's direct retry of a launch that still waits runs immediately, without a paced turn.
