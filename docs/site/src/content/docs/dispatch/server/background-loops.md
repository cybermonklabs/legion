---
title: Background loops
---

**Woken loops** run on a wake or when work is due, and can also run at startup.
A `duty.RunWoken` loop with no work owed and no due time waits for a wake without polling the database.

**Boot passes and fills** start at boot rather than on a recurring schedule.
Some finish before the server accepts requests, while others start in the background.
Some retry unfinished work.

**Timers that stay** check for work even without a notification, for example when a GitHub event never arrived.
Where a timed pass uses a database lease and records its period, only one process serves that period.

**Held duties** use a renewable database hold so one process can keep doing the work until it releases or loses the hold.
Unlike a lease for a single pass, the hold can span multiple passes or deliveries.

One shared **PostgreSQL listener** per process delivers notifications to document room sync and the woken loops registered with it.
Features that need their own connection can still use a separate listener.

In [`cmd/dispatch`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/cmd/dispatch), the comment at each loop's start states its class.
The comment block above `leaseCallers` in [`main.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/main.go) defines the classes.
See [`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) for scheduling and holds, and [`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) for the shared listener.
