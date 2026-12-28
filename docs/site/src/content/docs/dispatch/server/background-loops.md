---
title: Background loops
---

The comment above `main` in [`main.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/main.go) defines the background-work classes.
In [`cmd/dispatch`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/cmd/dispatch), the comment at each start states its class.
The code owns the class definitions and the inventory of starts; this page does not copy either.
A loop runs only in a process whose roles start it: the job table in [`roles.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/roles.go) names each job's roles, and [Roles](/legion/dispatch/running-dispatch/#roles) lists the jobs of each role.

[`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) owns scheduling, leases and renewable holds.
A `duty.RunWoken` loop with no work owed and no due time waits for a wake without polling the database.

One shared **PostgreSQL listener** per process delivers notifications to document room sync, the delivery live hub and the woken loops registered with it.
Features that need their own connection can still use a separate listener.
The [event wake](/legion/dispatch/server/processes/#event-wake) of a process whose roles include `api` or `worker` signals the listener's readers of the event log too, from a read of its own every 50 ms, so they need no notification.

[`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) owns the shared listener.
