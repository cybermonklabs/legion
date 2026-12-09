# A document test that waits for a room's appends

`settleCurrentGeneration` (`packages/envoy/internal/dispatch/docs/service_test.go`) waits for a room's live updates to reach its persistence and land, and then settles the room.
That wait is a queue.
A room's appends go through the service's room-appends pool of 8 connections.
The queue grows with the number of rooms sharing the pool and with the machine's load, so a fixed span on the wait fails whenever the queue outgrows it.

`awaitRoomAppends` waits on the room's idle signal, with `testwait.Context(t)` as its only bound.
That context ends 30 s before the test binary's deadline, so a failure names the append wait instead of the binary timing out.
Under `-timeout 0`, the wait has no deadline.

`requireDocument` (`packages/envoy/internal/dispatch/docs/require_document_test.go`) checks live text before it calls `settleCurrentGeneration`.
It then checks the latest stored version and the live tree.
Its fixtures use `newTestServiceOnClock` with a held fake clock, so no assertion waits for the production settlement delay to elapse.
