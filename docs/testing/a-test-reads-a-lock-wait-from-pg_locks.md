# A test reads a lock wait from pg_locks

A Go test that waits for a backend to queue on a lock, or checks that one still waits, reads it through `lockwaittest.Waiting` or `WaitingOn` or `pg_blocking_pids`, never from `wait_event_type` or `wait_event`, which read nothing each time the waiter is woken.
`lockwaittest`'s package documentation gives why and what was measured.

A test for one request watches that request's backend process id, not a waiter count.
Background work can satisfy a count, even when it is scoped to one holder.
For a test of `packages/envoy/internal/dispatch/api`, `OneConnectionHandler` (`packages/envoy/internal/dispatch/api/apitest/testserver/ask_turn.go`) runs the request on a pool of one connection.
It returns a `storetest.CurrentPID`, a function that reads the process id of that connection's backend.
The backend can change while the request runs: when a limit of the request closes the connection, such as the limit on the write that records the use of its session, the pool opens another one.
Pass the function itself to `storetest.WaitForQueuedBehind`, which waits for the backend of the moment to queue behind a lock the test's transaction holds.
A test that reads the locks itself calls the function at each look, never once before the request.
Its second return value is true when the request answers before it queues.
When it is true, fail the test, even when the answer has the expected status.
`apitest.StartBehind` does so for a request that uses more than one connection: it watches each one that the request has used.

The other `storetest` helpers that read a lock wait name their backends too:

- `storetest.WaitForEachQueuedBehind` waits until each backend it is given queues behind a lock the test's transaction holds.

- `storetest.WaitForQueuedBehindBackend` waits until one backend queues behind a lock that another backend holds, such as a request held in its read phase; `storetest.QueuedBehindBackend` reads that once.

- `storetest.LockWaitersFrom` counts the backends queued behind the test's lock whose `application_name` is one it is given, such as a `storetest.Planned` pool's `storetest.PlannedApplication`, or starts with one of them and a `/`, as the separate pools of a store opened under that name do (`<name>/dispatch-leases`).
  `storetest.SessionsBehind` and `storetest.WaitForSessionBehind` match a name the same way.

- `storetest.HoldsTransactionID` reports whether one backend holds a transaction id.

- `internal/dispatch/store` cannot import `storetest`, so its tests use `singleConnection`, `awaitBlockedBy` and `runnerBackend` (`lock_queue_test.go`): one backend's pid, a wait for that backend to wait on a holder, and the migration runner's backend.
  The runner holds the migration key, session-level, on the connection it applies a migration on, for as long as that migration waits for a lock, and no other session of a test's database holds it.
  A second session that asks for a row the holder has locked waits on the first waiter's tuple lock, so `pg_blocking_pids` names the first waiter and not the holder; `waitingBehind` walks the queue past it.

A test that must hold or fail the writes of one server alone gives that server's pool an identity of its own in `application_name` (`store.SessionName`), and its trigger and its waits match that name.
They read the backend's process id again at each look.
A pool replaces a connection that it loses, and a hold on the old process id then never fires: the write goes on, and the test fails with words that point at the product.

The daemon's `testpg.WaitsBehindTheBarrier` watches a writer wait behind the exclusive project barrier, then cancels the writer, releases the barrier and waits for the writer to return.
`testpg.ReturnsUnheld` checks that a writer returns with no barrier held; an ordinary refusal still counts as a return.
A writer's panic fails the test in either check, whatever the check returns, so no control can pass on a panic.
A control that panics on purpose captures the report, so that the test's output does not show it as a failure.
