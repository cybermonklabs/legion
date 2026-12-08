---
title: Background loop shapes and leases
parent: dispatch-platform
depends_on: [dispatch-store]
paths: [packages/envoy/internal/dispatch/duty]
---
The shapes Dispatch's background loops run in, and the lease that keeps two processes from doing one loop's work at once.
`RunWoken` is the change-driven loop: one pass at start, then a pass only when its wake is signalled or a due time its last pass returned comes round, never sooner than its least gap after the last pass started, so an idle database costs it nothing.
`RunJittered` is the timer loop for work GitHub gives no change to wake on: a random first delay within one interval, then the interval less up to a tenth of it after every pass, drawn afresh every time (`JitteredWithin`), so no wait is longer than the interval; a leased pass of it hands `Exclusive` a period of 0.9 of the interval (`LeasePeriod`), shorter than every such wait, so a lone loop's tick is never refused as a period its own last pass served.
`RunLeasedAfterEachPass` is the pass-paced timer loop: it calls `Exclusive` at start, then waits the duration returned by the pass after that call returns; if the pass did not run, it waits the configured interval.
`RunLeasedAfterEachPassTo` runs the same loop with the caller's logger.
The first call uses the configured interval as its lease period, and each later call uses the wait before it, so a slow pass delays the next start without shortening that wait.
Block-index reconciliation uses `RunLeasedAfterEachPassTo`, waiting 2 s after a full batch and 30 s otherwise.
`Exclusive` is the lease these loops may run a pass under: a session-level two-key advisory lock on a connection of its own, and, for a loop with a period, a record of the period's pass in `duty_passes`, so a timer loop runs once per period across the processes; a woken loop takes it with no period, and retries an attempt whose lease another process held or it could not take until a pass of its own runs.
`Hold` is the other shape, for work one process does for as long as it can rather than one pass at a time: a named row in `duty_holds` taken and renewed on the holder's own pool, lapsing on the database's clock so no two hosts' wall clocks are compared, reported lost to its holder before it lapses, and released by a delete that notifies `dispatch_duty_holds` in the same statement, which wakes a standby at once.
`Lapse` ends a hold the same way but keeps the row, its token and its holder, with the expiry set to the database's `now()`, so the next holder reads through `HoldToken` what the one before it recorded.
The events outbox's publisher holds `dispatch-outbox`, and each delivery intake holds its durable's name on the lease pool.
A caller hands `duty` the lease pool; `duty` takes its advisory locks through `store/advisorystore` and uses the `duty_passes` and `duty_holds` tables that store migrations create.
