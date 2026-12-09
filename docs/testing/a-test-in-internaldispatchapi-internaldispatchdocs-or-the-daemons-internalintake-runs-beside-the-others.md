# A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others

Each of `packages/envoy/internal/dispatch/api`, `packages/envoy/internal/dispatch/docs` and `packages/daemon/internal/intake` holds to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other), and its `TestMain` sets how many run at once: 8 in api, 6 in docs, 4 in intake.
Each test already has a database and a server or document service of its own (`storetest.Open`;
in intake `testpg.Clone` and a NATS server of `testnats`' pool, one per test that holds one), so run alone it spends most of its time waiting on Postgres while the machine's other cores sit idle.

A test stays serial when it, or a helper it calls, changes or measures something the whole test process shares:
the default logger (`logtest.SetDefault`, `slog.SetDefault`), the environment (`t.Setenv`), a package variable, flags, the GC or `GOMAXPROCS`, heap statistics or goroutine counts, or pmdoc's schema manifest, display tree version or block ID generator (`pmdoc.UseManifestForTest`, `pmdoc.UseStagedBlockForTest`, `pmdoctest.UseBlockSchema`, `pmdoc.SetDisplayTreeVersionForTest`, `pmdoc.SetBlockIDGenerator`), or holds a wall-clock bound that missed under parallel load, or writes through another package's test hook.
Its first line says which ([the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)).
A docs test that reads the document service's lines gives each service it builds a logger of its own (`Deps.Logger`, which also reaches the store `New` builds, the service's ygo server and its duty loops), sets its own in the `logger` field of each store it builds itself, and runs beside the others;
only a test of the default itself sets the default logger (`TestAServiceWithNoLoggerWritesWhereTheDefaultPointsAtEachLine`).

A test that reads `pg_locks` or `pg_stat_activity` names its own database in the predicate (`database = (select oid from pg_database where datname = current_database())`, or `datname = current_database()`), unless it reads only the backend id of a connection the test holds.
The tests beside it hold the same tables, OIDs and lock keys in databases cloned from the same template, so a predicate on a relation or a lock key alone counts their waiters as its own.
The exception covers a read that asks only about the held backend: which locks it waits for or holds (`storetest.LockWaitsOf`, `holdsTransactionID` in `item_row_owner_lock_test.go`), or whether it waits behind the test's own holder (`storetest.QueuedBehind`, `storetest.WaitForQueuedBehind`).
A database predicate would hide the `transactionid` lock that `holdsTransactionID` reads, since that lock's `pg_locks.database` is NULL.
The exception does not cover a count of every backend queued behind the test's holder (`storetest.LockWaiters`, `storetest.WaitForLockWaiters`), though the holder's connection is the test's own.
The count follows `pg_blocking_pids` from backend to backend, and through a lock on a shared object, such as a role or a database, that chain can reach a backend of another database.

A test beside seven others shares the runner's four cores with them, so a test that proves two calls run at once, or that a request does not wait on something, by how many milliseconds it took, fails on a correct product whenever the machine is busy.
Prove it by the order of events instead, with the test binary's deadline as the only bound (`testwait.Receive`): hold each call at the stand-in until all of them have arrived, or hold the thing the request must not wait on until after its response (`comment_delivery_sender_test.go`, `TestMentionLookupsOfOneCommentRunAtOnce`).
A product bound the test does not mean to race takes a value past any run through a field of the server that only a test sets, as `server.duplicateBound` does; a package variable would change it for the parallel tests beside it (`duplicates_test.go`, `nearCopyVerdictOptions`).

A test in `internal/dispatch/docs`, and a helper it calls (`storetest`, `lockstep`, `docstest`), registers its cleanups with `testcleanup.Add(t, f)`, not `t.Cleanup(f)`.
testing keeps a finished parallel test, and every closure its cleanups captured, until the package's last parallel test ends, so a document service, a room of a 400 KB document or a peer that a cleanup shuts down stays live for the rest of the run;
`testcleanup.Add` lets go of it once the cleanup has run.
Under the race detector every live byte costs about three (the heap and the detector's shadow of it), and envoy-go-race-docs fails its step when the binary passes 8 GB (`.github/workflows/ci-job-envoy-go-race-docs.yaml`).

A docs test stays serial, and says so on its first line with what it measured, when run alone it adds far more memory than the others:
a few hundred megabytes or more of live heap after a collection, about three times that under the race detector.
Beside the package's other tests such a test would take the binary toward the step's limit.
