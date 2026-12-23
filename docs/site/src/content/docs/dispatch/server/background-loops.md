---
title: Background loops
---

Dispatch's background work falls into five classes.
A woken loop runs on a wake, a retry or a due time, and may also run at startup.
A boot pass or fill starts at boot, and may retry unfinished work without becoming a recurring pass.
A timer that stays checks for work on a recurring schedule even without a notification.
A held duty keeps a renewable hold across passes or deliveries.
A per-process worker serves one process's own connections or memory.
The code in [`cmd/dispatch`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/cmd/dispatch) owns the inventory of starts; this page does not copy it.

[`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) owns scheduling, leases and renewable holds.
A `duty.RunWoken` loop with no work owed and no due time waits for a wake without polling the database.

One shared **PostgreSQL listener** per process delivers notifications to document room sync and the woken loops registered with it.
Features that need their own connection can still use a separate listener.
Every handler and callback of the shared listener runs on the goroutine that reads and pings its connection, so a handler must not block: a wait delays every notification on every channel of the process, and a long wait holds off the ping that finds a half-open connection.

[`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) owns the shared listener.
