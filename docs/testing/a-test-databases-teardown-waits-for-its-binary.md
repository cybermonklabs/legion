# A test database's teardown waits for its binary

`packages/daemon/internal/testpg/testdb.Drop` retries PostgreSQL's 42501 (`insufficient_privilege`) and 55006 (`object_in_use`) refusals until its context ends.
A test that creates one database (`testdb.PlainDatabase` and `internal/store`'s `emptyStore`) takes `testwait.TeardownContext(t)` in its cleanup, bounded to stay before go test's alarm and finite under `-timeout 0`.
A clone teardown after `testdb.Template.Main` takes `testwait.TeardownDeadline`:
the binary's parsed `-timeout` plus its post-test grace, because Go stops its own alarm when `m.Run` returns.

Never give `Drop` `context.Background()`.
A correct backend can take longer than an arbitrary retry span to exit under load.
When the binary's bound does end, the error names the database and the backends still attached from `pg_stat_activity`;
clear those backends rather than retrying the test.

A Bun test's database (`ownDatabase` of `@legion/test-fixtures/postgres`, the Dispatch test stack's among them) drops it in at most two attempts with one wait between them, where `testdb.Drop` retries until its context ends.
On a 55006 it prints the backends still attached from `pg_stat_activity`, waits through `until` of `@legion/test-fixtures/wait` until those backends have left, and drops once more; a second 55006 fails naming the backends attached then.
Its wait ends at the row's guard under `bun test` and at `LEGION_PROOF_DEADLINE_MS` outside it, and past that the drop fails naming each backend still attached, with its pid and state.
The drop's own failure moves on only once its connection has closed, so a wait around the drop that ends at the same deadline names those backends from `dropsWaiting` (`packages/claude-envoy/tests/codex-shared-real.test.ts`).

Dispatch's `packages/envoy/internal/dispatch/store/storetest.Run` waits for its drops up to the same kind of bound (`testdb.TeardownDeadline` of Envoy's `internal/testpg/testdb`) and then returns the tests' exit code, naming each database whose drop was still waiting.
A database it leaves there, or that a killed binary leaves, is the next binary's to drop once the server has ended the binary's owner connection, which holds its run's lock while it runs, never a running binary's (`docs/testing/a-database-a-go-test-creates.md`).
