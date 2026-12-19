# A test reads a lock wait from pg_locks

A Go test that waits for a backend to queue on a lock, or checks that one still waits, reads it through `lockwaittest.Waiting` or `WaitingOn` or `pg_blocking_pids`, never from `wait_event_type` or `wait_event`, which read nothing each time the waiter is woken.
Envoy's `internal/textcheck` holds Envoy, Envoy's infra and the daemon to this;
`lockwaittest`'s package documentation gives why and what was measured, and the check's doc comment the forms it names and misses.

A test for one request watches that request's backend process id, not a waiter count.
Background work can satisfy a count, even when it is scoped to one holder.
In `packages/envoy/internal/dispatch/api`, `oneConnectionHandler` (`ask_turn_test.go`) runs the request on one backend of its own.
It returns that backend's process id.
Pass the id to `storetest.WaitForQueuedBehind`, which waits for that backend to queue behind a lock the test's transaction holds.
Its second return value is true when the request answers before it queues.
When it is true, fail the test, even when the answer has the expected status.

The other `storetest` helpers that read a lock wait name their backends too:

- `storetest.WaitForEachQueuedBehind` waits until each backend it is given queues behind a lock the test's transaction holds.

- `storetest.WaitForQueuedBehindBackend` waits until one backend queues behind a lock that another backend holds, such as a request held in its read phase; `storetest.QueuedBehindBackend` reads that once.

- `storetest.LockWaitersFrom` counts the backends queued behind the test's lock whose `application_name` is one it is given, such as a `storetest.Planned` pool's `storetest.PlannedApplication`.

- `storetest.HoldsTransactionID` reports whether one backend holds a transaction id.

- `storetest.NewRunningCall` names the backends of one call that runs on a connection the product picks.
  The test marks the context it hands the call with the recorder's `Within`, and runs the call on a pool the recorder traces (`storetest.TracedStore`).
  `storetest.WaitForRunningQueuedBehind` then waits for a backend running a statement under that context to queue behind the test's lock.

- `internal/dispatch/store` cannot import `storetest`, so its tests use `singleConnection`, `awaitBlockedBy` and `runnerBackend` (`lock_waits_test.go`): one backend's pid, a wait for that backend to wait on a holder, and the migration runner's backend.
