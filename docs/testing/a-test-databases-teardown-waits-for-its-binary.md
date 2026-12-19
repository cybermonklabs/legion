# A test database's teardown waits for its binary

`packages/daemon/internal/testpg/testdb.Drop` retries PostgreSQL's 42501 (`insufficient_privilege`) and 55006 (`object_in_use`) refusals until its context ends.
A test that creates one database (`testdb.PlainDatabase` and `internal/store`'s `emptyStore`) takes `testwait.TeardownContext(t)` in its cleanup, bounded to stay before go test's alarm and finite under `-timeout 0`.
A clone teardown after `testdb.Template.Main` takes `testwait.TeardownDeadline`:
the binary's parsed `-timeout` plus its post-test grace, because Go stops its own alarm when `m.Run` returns.

Never give `Drop` `context.Background()`.
A correct backend can take longer than an arbitrary retry span to exit under load.
When the binary's bound does end, the error names the database and the backends still attached from `pg_stat_activity`;
clear those backends rather than retrying the test.

Dispatch's `packages/envoy/internal/dispatch/store/storetest.Run` waits for its drops up to the same kind of bound (`testdb.TeardownDeadline` of Envoy's `internal/testpg/testdb`) and then returns the tests' exit code, naming each database whose drop was still waiting.
A database it leaves there, or that a killed binary leaves, is the next binary's to drop once the server has ended the binary's owner connection, which holds its run's lock while it runs, never a running binary's (`docs/testing/a-database-a-go-test-creates.md`).
A test's own cleanup that drops such a database passes over one already gone (`dropDatabases` in `storetest`'s tests), since a sweep may drop it first.
