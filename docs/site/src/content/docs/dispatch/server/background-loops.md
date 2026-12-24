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

Every handler and callback of a process's shared PostgreSQL listener runs on the goroutine that reads and pings its connection, so a handler must not block: a wait delays every notification on every channel of the process, and a long wait holds off the ping that finds a half-open connection.
