# A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others

Each test package of `packages/envoy/internal/dispatch/api` (`tests/<subject>`), `packages/envoy/internal/dispatch/docs` and `packages/daemon/internal/intake` holds to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other).
Each `TestMain` limits how many tests run at once: 8 in each of the API's test packages, 6 in docs, and 8 in each of the two Bazel shards of `intake_test_shard_1` (`shard_count = 2`).
Each intake shard starts its own PostgreSQL server and pool of eight NATS servers.
Each test already has a database and a server or document service of its own (`storetest.Open`;
in intake `testpg.Clone` and a NATS server of `testnats`' pool, one per test that holds one), so run alone it spends most of its time waiting on Postgres while the machine's other cores sit idle.

A test stays serial when it, or a helper it calls, changes or measures something the whole test process shares:
the default logger (`logtest.SetDefault`, `slog.SetDefault`), the environment (`t.Setenv`), a package variable, flags, the GC or `GOMAXPROCS`, heap statistics or goroutine counts, or pmdoc's schema manifest, display tree version or block ID generator (`pmdoc.UseManifestForTest`, `pmdoc.UseStagedBlockForTest`, `pmdoctest.UseBlockSchema`, `pmdoc.SetDisplayTreeVersionForTest`, `pmdoc.SetBlockIDGenerator`), or holds a wall-clock bound that missed under parallel load, or writes through another package's test hook, or holds more test-database connections at once than one slot of [the connection budget](the-test-connection-budget.md#the-test-connection-budget) (`testdb.SlotConnections`).
A `//nolint:paralleltest // reason` directive immediately above the function says which ([the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)).
A docs test that reads the document service's lines gives each service it builds a logger of its own (`Deps.Logger`, which also reaches the store `New` builds, the service's ygo server and its duty loops), sets its own in the `logger` field of each store it builds itself, and runs beside the others;
only a test of the default itself sets the default logger (`TestAServiceWithNoLoggerWritesWhereTheDefaultPointsAtEachLine`).

To preserve an expiry period, create its data after `t.Parallel()` returns.
Data created before that call ages while the subtest waits for its parent to return and a parallel slot.

A test that reads `pg_locks` or `pg_stat_activity` names its own database in the predicate (`database = (select oid from pg_database where datname = current_database())`, or `datname = current_database()`).
The tests beside it hold the same tables, OIDs and lock keys in databases cloned from the same template, so a predicate on a relation or a lock key alone counts their waiters as its own.

A test beside seven others shares the runner's four cores with them, so a test that proves two calls run at once, or that a request does not wait on something, by how many milliseconds it took, fails on a correct product whenever the machine is busy.
Prove it by the order of events instead, with the shared wait as the only bound (`testwait.Receive`: the test binary's deadline less its margin, and in the daemon's `internal/intake` the end of its span where that comes first): hold each call at the stand-in until all of them have arrived, or hold the thing the request must not wait on until after its response (`comment_delivery_sender_test.go`, `TestMentionLookupsOfOneCommentRunAtOnce`).
A product bound the test does not mean to race takes a value past any run through a field of the server that only a test sets, as `TestServerOptions.DuplicateBound` sets the server's `DuplicateBound`; a package variable would change it for the parallel tests beside it (`NearCopyVerdictOptions`, `packages/envoy/internal/dispatch/api/apitest/testserver/duplicates.go`).

The shared wait ends before the test binary's deadline, by a quarter of the binary's time limit and at most 30 s (`testwait.Margin`).
So in a small target, with its limit of 60 s, a wait must end within about 43 s of the binary's start.
After that, a wait whose fact does not hold yet fails at once.

A test of `internal/dispatch/api` or `internal/dispatch/docs`, and a helper it calls (`apitest`, `storetest`, `lockstep`, `docstest`, `xidwindowtest`), registers its cleanups with `testcleanup.Add(t, f)`, not `t.Cleanup(f)`.
testing keeps a finished parallel test, and every closure its cleanups captured, until the package's last parallel test ends, so an API test's server with its route tables, route index and delivery attributor, or a document service, a room of a 400 KB document or a peer that a cleanup shuts down, stays live for the rest of the run;
`testcleanup.Add` lets go of it once the cleanup has run.
Under the race detector every live byte costs about three (the heap and the detector's shadow of it), and each package's race targets share the runner's memory with the leg's other tests: the `resources:memory` tag of each, in its package's `BUILD.bazel` or, for the API's tests, in `packages/envoy/internal/dispatch/api/tests/parts.bzl` (`SHARD_TAGS` for the shards of each package's go_test but `dependencies`', and the part's own tags for a target that runs a group of its tests), is what Bazel sets aside for it.
Each shard of an API test package's go_test, except the one of `dependencies`, also reserves four CPUs (`cpu:4` in `SHARD_TAGS`): it runs eight tests at once under the race detector beside its own PostgreSQL server, and run four at a time the shards used 2.6 to 7.1 CPUs each, 4.2 at the median.
With one CPU reserved for each shard, Bazel put more work on the runner than its CPUs could run, and the time-bound tests beside the shards passed their limits.

A docs test stays serial, and gives what it measured in that directive, when run alone it adds far more memory than the others:
a few hundred megabytes or more of live heap after a collection, about three times that under the race detector.
Beside the package's other tests such a test would take the binary toward the runner's memory.
