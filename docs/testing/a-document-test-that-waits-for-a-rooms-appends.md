# A document test that waits for a room's appends

`settleCurrentGeneration` (`packages/envoy/internal/dispatch/docs/service_test.go`) waits for a room's live updates to reach its persistence and land, and then settles the room.
That wait is a queue.
A room's appends go through the service's room-appends pool of 8 connections.
The queue grows with the number of rooms sharing the pool and with the machine's load, so a fixed span on the wait fails whenever the queue outgrows it.

`awaitRoomAppends` waits on the room's idle signal, with `testwait.Context(t)` as its only bound.
That context ends 30 s before the test binary's deadline, so a failure names the append wait instead of the binary timing out.
Under `-timeout 0`, the wait has no deadline.

`requireDocument` (`packages/envoy/internal/dispatch/docs/require_document_test.go`) settles the room itself, so none of its assertions waits for a settle timer.
A test that calls it runs its service on `clocktest.Held()`, so that no timer of the service fires while it asserts.
