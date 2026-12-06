# A test database's teardown waits for its binary

`packages/daemon/internal/testpg/testdb.Drop` retries PostgreSQL's 42501 (`insufficient_privilege`) and 55006 (`object_in_use`) refusals until its context ends.
A test that creates one database (`testdb.PlainDatabase` and `internal/store`'s `emptyStore`) takes `testwait.TeardownContext(t)` in its cleanup, bounded to stay before go test's alarm and finite under `-timeout 0`.
So does `internal/store`'s `migrateThrough`, for the drop of the empty database it replaces with a template's copy.
A clone teardown after `testdb.Template.Main` takes `testwait.TeardownDeadline`:
the binary's parsed `-timeout` plus its post-test grace, because Go stops its own alarm when `m.Run` returns.
`internal/store`'s `TestMain` drops `migrateThrough`'s templates under the same deadline.

Never give `Drop` `context.Background()`.
A correct backend can take longer than an arbitrary retry span to exit under load.
When the binary's bound does end, the error names the database and the backends still attached from `pg_stat_activity`;
clear those backends rather than retrying the test.
