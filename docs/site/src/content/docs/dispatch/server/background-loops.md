---
title: Background loops
---

The comment above `main` in [`main.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/main.go) defines the background-work classes.
In [`cmd/dispatch`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/cmd/dispatch), the comment at each start states its class.
The code owns the class definitions and the inventory of starts; this page does not copy either.

[`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) owns scheduling, leases and renewable holds.
A `duty.RunWoken` loop with no work owed and no due time waits for a wake without polling the database.

One shared **PostgreSQL listener** per process delivers notifications to document room sync and the woken loops registered with it.
Features that need their own connection can still use a separate listener.

[`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) owns the shared listener.

[Legion facts](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/legionfacts/consumer.go)
uses those wakes to refresh the affected issues. A run can move the phase-work row for a step of
a role the issue's plan defines. A failed run that sends its task back can also record a sent-back handoff.
