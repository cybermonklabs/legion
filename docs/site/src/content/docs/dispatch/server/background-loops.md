---
title: Background loops
---

**Woken loops** run at startup and again on a wake or when work is due.
Without a wake or a due time, they arm no timer and send no database statement.

**Boot passes** start at boot rather than on a recurring schedule.
Some finish before the server accepts requests, while others start in the background.
Some retry unfinished work; `embedqueue.runCoverage` also repeats the identity and issue-source steps.

**Timers that stay** check for work even without a notification, for example when a GitHub event never arrived.
Where a timed pass uses a database lease and records its period, only one process serves that period.

**Held duties** use a renewable database hold so one process can keep doing the work until it releases or loses the hold.
Unlike a lease for a single pass, the hold can span multiple passes or deliveries.

Each process uses **one shared PostgreSQL listener** for the woken loops and document room sync.
Features that need their own connection can still use a separate listener.

[`packages/envoy/cmd/dispatch/main.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/main.go) identifies each loop in its loop inventory and points to its implementation.
See [`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) for scheduling and holds, and [`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) for the shared listener.
