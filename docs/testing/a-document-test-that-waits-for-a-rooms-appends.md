# A document test that waits for a room's appends

`settleCurrentGeneration` (`packages/envoy/internal/dispatch/docs/service_test.go`) waits for a room's live updates to reach its persistence and land, and then settles the room.
That wait is a queue.
A room's appends go through the service's room-appends pool of 8 connections.
The queue grows with the number of rooms sharing the pool and with the machine's load.
A fixed 10 s clock on it failed `TestSetAskBlockTextRefusalOfEveryBrokenBodyLeadsToAValidDecision` (2026-11-16, 288 CPUs).
At the timeout all 8 connections were in use, with 1449 s of acquire waiting in total, and the same wait issued again returned at once.

`awaitRoomAppends` waits on the room's idle signal, with `testwait.Context(t)` as its only bound.
That context ends 30 s before the test binary's deadline, so a failure names the append wait instead of the binary timing out.
Under `-timeout 0`, the wait has no deadline.

In a scratch test, 24 rooms whose appends each held their connection for 4 s settled in about 12 s.
The old 10 s clock failed 8 rooms in each of 2 runs.
