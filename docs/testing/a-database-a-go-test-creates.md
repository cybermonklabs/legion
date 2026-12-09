# A database a Go test creates

A Go test that creates a Postgres database writes `create database … strategy file_copy`, as `packages/envoy/internal/dispatch/store/storetest` and each module's `internal/testpg/testdb` do.
Without it, PostgreSQL 15 and later copy the source database through the write-ahead log, every page of it:
4.4 MB of log for an empty database made from `template1`, and 6.4 MB for a clone of Dispatch's migrated template, which made one run of the `api` and `docs` packages write 16 GiB of log.
A file copy writes a few hundred bytes.
`storetest`'s own test fails when a clone writes more than a hundredth of its template's size, and each module's `internal/textcheck` test `TestEveryCreatedDatabaseIsAFileCopy` fails on any line of the module's Go files that opens a database's creation in a string without `strategy file_copy` on the same line.

The same test then runs `testdb.WithoutJIT(name)` on the database it made (`alter database … set
jit = off`; `internal/testpg/testdb` in each module), so every session on it starts with JIT off, as production's database does:
Dispatch runs on Cloud SQL, which does not support PostgreSQL's LLVM JIT (https://cloud.google.com/sql/docs/postgres/features, "Unsupported features"), and CI's Postgres image runs with `jit = on`.
Under it a statement whose estimate passes `jit_above_cost` compiles before it runs:
in `internal/dispatch/refs` one oracle statement spent 445-475 ms of each 453-564 ms run compiling, 200 times a run.
The setting is the database's, and a clone does not copy its template's, so each database takes it when it is made, a template included.
Each module's `internal/textcheck` test `TestEveryCreatedDatabaseRunsWithoutJIT` fails on any function that opens a database's creation in a string and calls no `WithoutJIT`, and `TestEveryDatabaseRunsWithoutJIT` (Dispatch's `storetest`, the daemon's `testpg`) reads `jit = off` from the source `database` on each kind of database those harnesses hand out.

In Envoy, a test that already holds a server's URL makes its database with `internal/testpg/testdb`'s `DatabaseOn`, never `internal/testpg`'s:
`testpg` links testcontainers, whose package init walks every process on the machine before any test runs, and on a box running some 26,000 processes that cost a test binary about 9.8 seconds of start (`GODEBUG=inittrace=1`).
`testpg.URL`, which may start a container, keeps that cost for the tests that need it.
The broker's `storetest` holds itself to it: `TestStoretestLinksNoContainerRuntime` fails when its dependencies reach testcontainers.

A test that needs the schema takes a clone of a template its package migrated once, rather than running the migrations itself:
`packages/daemon/internal/testpg`'s `Clone` answers the clone's URL, `ClonePool` an open `pgxpool` on it and `CloneStore` the opened store, each dropped when the test ends, and the package's `TestMain` is `testpg.Main("<prefix>", m.Run)`, which drops the template when the run ends and composes with the `TestMain` a package already has (`testpg.Main(prefix, func() int { return testnats.Main(m) })`).
`packages/envoy/internal/dispatch/store/storetest`'s `Open` gives each test a clone of Dispatch's schema in the same way, but the template it clones is the server's, not the package's (below).
The broker's `packages/envoy/internal/cipher/store/storetest` (`URL`, `Open`) copies a template that is the server's too: one per login and migration set, `broker_template_<digest of the embedded migrations>_<login key>` (the login key is 12 hex digits of the SHA-256 of the login's name), owned by that login and made once under an advisory lock taken in the server's `postgres` database.
Every broker test binary of a run, and of every later run of the same migrations on that server as that login, copies it, so no binary owns it.
It is the login's because Postgres copies a database only for its owner, a superuser, or where the database is marked a template, and a copy keeps its template's owner of schema and tables:
another login's template would refuse the copy, or hand it a schema and tables that login owns.
It differs from Dispatch's in two ways.
Nothing drops it, where a process that builds Dispatch's Open template drops each other `dispatch_shared_v1_` template of its login that no running process holds, and never a `broker_template_` one (below).
A test drops its own copy in its own cleanup (`testdb.AdminPool.DatabaseOn`) and waits for that drop's checkpoint, since no broker package has a `TestMain` that would wait for drops left running.
The broker harness owns one admin pool of up to four connections per test binary for `BROKER_TEST_DATABASE_URL` because that login and database outlive the binary.
Calls to `testdb.DatabaseOn` always use direct connections so they cannot keep a temporary login or admin database open after its test.
CI gives each job a server of its own; on a server that outlives runs, as a dev box's does, each login and set of migrations leaves one broker template, and a change to how `Migrate` applies the files that leaves them as they are reuses the template the earlier code built.
`drop database broker_template_<digest>_<login key>` makes the next run build it again, and the `broker_test_<hex>` copies a killed test binary left are dropped the same way when no run is going.
`testdb.Database` is still there for a test that wants an empty database:
`internal/record`'s own tests apply part of the migration set by hand and assert what `Migrate` then returns, which a migrated clone would not let them do.
`internal/store` cannot import `internal/testpg`, which imports it.
Both use `packages/daemon/internal/testpg/testdb.Template`, which migrates once, makes separate file-copy clones and waits for every drop:
`testpg.Main` supplies the daemon's migration for the packages that clone through `testpg`, and `internal/store`'s own `TestMain` supplies it for the store's tests.
The store's `migratedStore` takes a clone of that migrated schema for a test that only needs a migrated database.
`TestEveryStoreTestThatOnlyNeedsAMigratedDatabaseClonesOne` rejects a test or helper that creates an empty store and runs `Migrate` only for setup.
Tests of `Migrate` itself remain named as subjects in that inventory.
`emptyStore` makes an empty database and runs no migration, for tests whose subject needs an empty or earlier schema.
Most of those tests then call `migrateThrough(t, store, N)` to bring the database to migration N.
At the first call on a store `emptyStore` made, while its database holds no relation outside the server's schemas and its non-system catalog is unchanged since `emptyStore` made it, `migrateThrough` applies no migration.
`emptyStore` records that catalog's fingerprint once it has made the database: its namespaces, functions and types outside the server's schemas, its extensions, event triggers and large objects, and the database's own role settings (`pg_db_role_setting`).
So a schema, a function, a type, an extension or a database setting that a test made before `migrateThrough` keeps the call on the migrations, and the replacement loses nothing a test made.
The replacement drops the empty database and creates one under the same name as a file copy of a template migrated through N, with JIT off, and the store's pool, reset before the drop, opens its next connections on the copy.
Every other call, on a database that holds a relation or whose catalog changed, or at a second call on one store, applies the migrations as before.
A run keeps one template for each version its tests ask for (`migratedTemplate`), each built from the nearest template below it by the migrations between, and the package's `TestMain` drops them when the run ends, each through `testdb.DropTemplate`, the bounded, retrying drop of `testdb.Drop`.
On the pod's PostgreSQL 18.7 on 2026-12-05, a template was 8.3 MB through migration 1 and 12.0 MB through the newest of 235, and the tests named at most 136 versions in their first `migrateThrough` call, so a run's templates held at most 1.64 GB (1.52 GiB).
`TestMigrateThroughAnEmptyStoreGivesTheSchemaItsMigrationsGive` checks that a copy has the schema, the rows and the versions that migrations 1 to N give when applied one by one.
A copy keeps its template's `applied_at` for each version, set before the template is copied into the test's database.
`testdb` imports no package of the module except `internal/testwait`.
A panic, timeout or kill can leave `legion_store_test_template_<hex>`, `legion_store_template_<hex>` and pending clones behind.
After the test binary stops, remove each leftover with `drop database <name> with (force)`.
Each of those tests runs beside the others on databases and pools of its own, four at a time unless the command line names a `-parallel` (`storeTestParallelism`).
A pool writes its refusals, and `Transact`'s lines about a commit over that `*Pool` itself, to its own log (`Pool.log`), so a test reads its own lines there (`captureLog`) and never swaps the default logger.
`Transact`'s lines about a commit over any other `TxPool`, a test's wrapper of a `*Pool` included, go to the default logger.
`internal/daemon`'s tests boot daemons, which migrate the database they are given:
each test's daemons write in a clone of the package's template (`testDSN`), so a boot there finds the schema in place, and the tests run beside each other on databases of their own.
So do `internal/workflow`'s, each driving its engine over a clone of its own (`migratedPool`), four at a time unless the command line names a `-parallel` (`workflowTestParallelism`).

A scratch Dispatch that `internal/daemon`'s tests start from this process's build starts on a file copy of one template database, with JIT off, at a URL of `testdb.DatabaseURL` with no pgxpool key, because a child process reads it (`scratchDispatchClone`).
A boot on an empty database runs every one of Dispatch's migrations before it serves.
The template's build deletes the `duty_passes` rows its boot wrote, so a copy's periodic duties run at its boot as a fresh database's do.
A build that fails fails its test and every later test that asks for the template, with its error, and no test falls back to an empty database.
A scratch Dispatch of an archived checkout's binary still gets an empty database (`testdb.PlainDatabase`), since that binary migrates the schema of another build.
The package's `TestMain` drops the template (`scratchDispatchTemplateMain`), and a drop that fails makes the run fail.
A killed run can leave `dispatch_scratch_template_<hex>` and `dispatch_scratch_test_<hex>` databases behind: drop each with `drop database <name> with (force)` when no run is going.

Dispatch's store package cannot import `storetest`, which imports it, and its migration tests each need the schema as it stood at some earlier version.
Its own tests take `openMigratedTestStore(t, version)` (`store_test.go`): a file copy of a template migrated through that version, and `openTestStore(t)` is the copy of the newest one.
A run builds one template for each version its tests ask for, from the template of the nearest version below it, and an ask waits only for the build of the template it answers (`templateLadder`); the package's `TestMain` drops them all when the run ends.
A test that moves its copy further forward applies only the migrations past its version (`migrateAbove`), not the whole history again, and a test that only needs a schema takes a copy rather than running `Migrate` on an empty database, which only the tests of the runner itself do, and three tests that need an empty database.
Each case of `TestTheMigrationRefusesADatabaseItCannotRead` needs a database of another locale, which only template0 makes: a copy keeps its template's locale.
The fresh store of `TestThePullRequestReadMigrationsApplyOverAStoreAtTheMigrationBeforeThem` is a store migrated from empty, which the test compares the upgraded store with.
`TestTheMigrationsKeepTheVersionOfABtreeGinCreatedBeforeThem` creates the extension btree_gin at version 1.0 before any migration runs, and its subject is that every migration then keeps that version.

Every top-level test of the store package calls `t.Parallel()` as its first statement, or says on its first line, in a `// Not parallel:` comment, why it cannot: the default logger it swaps, a package variable it writes, a value of the process that every owner lock writes and it reads (the mode `lastOwnerLockMode` reads), the process's heap it measures, or a wall-clock bound it holds.
`TestEveryTestCallsParallelOrSaysWhyNot` (`parallel_rule_test.go`) fails naming each test with neither the call nor the comment.
Eight run at once (`storeTestParallelism`).

A timer of the store's own code that a test waits past runs on a clock the test sets to a `clocktest.Fake` and moves: the store's clock or the clock a health probe is given (`HealthyOn`, `HealthyOnBy`).
The store's clock is the Clock of `Store.locking`, which pgmigrate reads itself (a nil Clock as `clock.Real()`) and which `clk()` reads the same way for `lockMigrations`' pause, the held time a search items fill batch answers and the `issue_sessions` fill's retry pause alone.
On it run the runner's pause between two attempts, its lock watch, the bounds of a holder's diagnosis, `lockMigrations`' pause between two tries of the migration key, the time a search items fill batch answers it held the shared lock (`fillSearchItemsBatch`) and the `issue_sessions` fill's retry pause after a batch's nowait lock failed (`fillIssueSessionsBatch`).
No test waits out the key's pauses on the real clock.
Where several runners wait for the key at once, the test moves the fake past their pauses only while no session holds the key (`receiveEveryRunnerMovingPastTheKeyPauses`): the holder's bound on the restore of a concurrent build's settings runs on the same clock, and a move past it ends the restore and fails the boot.
The store's runner and its census run under one lock discipline (`Store.locking`, a `pgmigrate.Locking` of the store's clock, its lock timeout and its index build lock timeout), whose zero value every store `Open` returns keeps; a test gives the one store it runs a shorter lock timeout only where no verdict depends on how short it is, and a test whose verdict depends on it, one that reads that a wait lasted the timeout before it gave up, keeps production's 5 s.
A time the database judges, such as an expiry or a stamp of `now()`, is read off the database's clock (`select clock_timestamp()`), never off the test process's.
A window the database judges in a statement, such as a DPoP proof's record or a claim's retry window, is checked at an instant the test reads once off that clock and names to the store (`judgeAt` of `DPoPProofs` and `MachineLoginRevocations`, nil in every deployment), 1 s inside and 1 s past its cutoff; and beside those rows, with `judgeAt` nil, against that clock as it read around the call (`judgedAroundTheCall`): each try stages the cutoff a span past the clock, reads the clock just before and just after the call, and asserts the inside verdict where that bracket ends before the cutoff, the outside verdict where it begins at or past it, and nothing where it straddles it, until both are asserted.
The outside tries stage a span of zero, which the bracket begins past on any machine; the inside tries start at 10 ms and double after each try that does not reach the inside verdict, up to a minute.
A slow machine changes which verdict a try asserts, never whether it holds.
A statement that judges later than the database's clock by the span that reached the inside verdict, a minute at most, fails the row on any machine, and one that judges earlier by more than the time from the staging to the call fails it too: either way the row catches a shift of a minute wherever the call starts within a minute of the staging.

`storetest`'s `Open` clones a template that belongs to the Postgres server, not to one test binary.
The server keeps one such template for each set of migrations and each login, named `dispatch_shared_v1_<16 hex>_<12 hex>`.
The first 16 hex digits come from the embedded migration files (`store.MigrationsDigest`) and from the steps that `storetest` adds outside them (`templateForm`).
The last 12 hex digits come from the login.
Only the owner of a database, or a superuser, can copy a database that is not marked as a template, so each login makes and copies its own.
Every test process of that login on that server clones the same template.

`storetest.Main` and `storetest.Run` find or make Open's template in `TestMain`, before the first test, where `DISPATCH_TEST_DATABASE_URL` is set and the run is not `go test -list`.
So the first test of a package that opens a database pays for one clone only.
When each test binary made a template of its own, that first test paid 3.8 to 8.5 s for it in CI's envoy-go job.
Each binary writes one line to stderr for the template: `storetest: Open's template <name> on <host:port> found in <d>`, `… made in <d>`, or `storetest: Open's template on <host:port> could not be made after <d>: <error>`.
A template that cannot be made does not stop the binary, and each test that asks for it fails with the error.
A run of one test by name looks for the template even where that test opens no database, and makes the template where the server does not have it.

A process that finds the template uses it at once.
A process that does not find it takes the build lock, an exclusive advisory lock, in the server's `postgres` database, whatever database the URL names.
It then looks again, so two processes that start together make the template once.
The process that makes it builds it under a temporary name, migrates it, closes it to connections and then renames it, so a database of the template's name is always complete.
Each test process keeps one connection to the server's `postgres` database for its whole run (its `application_name` is `storetest template <pid>`).
On that connection it keeps the hold: a shared advisory lock on the template it uses.

A test process drops a server template in two places only, both around a build of its own.
A process counts a template that a drop stopped before its end left invalid (`datconnlimit = -2` in `pg_database`) as missing, and drops it under the build lock before it builds the template again.
That drop is safe though running processes may still keep the hold on it: Postgres refuses to clone or connect to an invalid database, so no process can still clone it.
Before it builds, a process also drops each unfinished build of its own login, a build whose process no longer holds the build lock.
That process stopped during the build; or a step failed and the process gave the build up, since a process whose build fails leaves the build on the server and goes on running; or the process lost its connection to the server's `postgres` database, and the build lock with it, while its migration, on a connection of its own, may still be writing the build.
No process can still finish such a build: a process whose step failed gave it up, and the steps that end a build (ending its sessions, closing it to connections and renaming it) run on the process's connection to the server's `postgres` database, which a stopped or disconnected process no longer has.
So the drop ends no build that could still finish.
After it builds, it sweeps: it drops each other `dispatch_shared_v1_` template of its own login that no running process holds, and writes `storetest: swept <name>, which no running test process holds` for each.
So a server that outlives runs, such as the container of `packages/envoy/scripts/dev-postgres.sh` or a pod's test server, keeps the templates in use and the newest one.
In CI the server of a job ends with the job.
After its tests, where every drop ended, `Run` writes `storetest: shared templates on <host:port> after this binary's tests: <names>`, with each `dispatch_shared_v1_` database on the server.

A process can lose its connection, and with it the hold, while it runs, and a sweep can then drop the template.
The next clone of Open's template in that process, or its next copy of the template for a `Filled`, then finds the template gone.
The process then finds or makes the template again, once, and writes its stderr line again, so no test fails for that.

The template's name does not cover the Go code of the migration runner (`prepareVersionTable`, `pgmigrate`).
After a change to the runner that leaves the migration files and `templateForm` as they are, a run on a server that outlives runs finds the template that the old runner built, and uses it.
On such a server, drop that template by hand when no run is going: `drop database <name> with (force)`, with the name in the binary's `found` line.
The next run then makes it again with the new runner.
Drop the `dispatch_template_…` and `dispatch_test_…` databases that a killed run left in the same way, when no run is going.

Every other template stays the test binary's own: each `OpenFrom` caller's and each `Filled`'s, which `storetest` drops at the binary's end, and the store package's per-version templates (above).
A package whose tests each need the same rows names a `storetest.Filled`, a key and a `Fill`: its template is a file copy of Open's, as the store package's per-version templates are copies of the nearest one below them, into which `Fill` writes the rows once before the template is closed to connections, and each test that calls `OpenFilled` gets a clone of it, statistics included.
Under `storetest.Main`, the first test that asks for a template of the binary's own makes it.
A package whose `TestMain` is `storetest.MainEager(m, filled...)` (or `storetest.RunEager` around another harness's Main) makes each `Filled` template it names in `TestMain`, after Open's, and writes one line to stderr for each (`storetest: template "<key>" made in <d>`).
The time moves from that test to `TestMain` and is not saved: it stays in the package's time, so a run of one test by name in such a package pays for those templates even where that test opens no database.
A `Filled` template that cannot be made fails each test that asks for it, with the error, as under `Main`.

`buildListCorpus` (`packages/envoy/internal/dispatch/api/priority_list_corpus_test.go`) pauses six row triggers that write side tables no list test reads.
The build names each trigger it pauses and never runs `disable trigger user`, so the BEFORE triggers that compute columns the tests read (`issues_search` and `artifacts_ref_key`) stay on.
The six write tables other than `issues` and `artifacts`.
The corpus keeps the rows and computed columns the list tests read.
The build turns the six on again before `settleSpeedCorpus`, so every clone holds each trigger the migrations made, on.
`listCorpus.hold` fails each test that reads the corpus when the corpus holds a row that one of the six writes, a computed column that is empty or stale, or a trigger of `issues`, `artifacts` or `priority_tuples` that is off.
`.github/scripts/list_corpus_census.py --before <path> --after <path>` compares the counts of the census line (`listCorpus.String`) that the runs of two heads logged, and fails on each count that differs or that the after side does not log.
By default every census record on both sides must contain all 25 comparison fields, including all ten later additions, and the reader checks each record before aggregation.
An absent field never selects an older schema, and another record cannot supply it.
An incomplete record exits 1 naming the first field it lacks; a before record cut short after two fields still names `done`.
Only `--before-admission pre-c5-9da42eed` admits the historical 15-field before capture through a fixed, reviewed declaration in the reader.
It binds the exact stored bytes of `.github/scripts/testdata/list-corpus-census/before.jsonl` to SHA-256 `fca3a20b469972b4a0830eb88f03b430c7b969b5e3c0babc198e9077f60f77e3` and documented producer `9da42eedda2cb3226218071ddb4382da51a31e6f`.
The fixture README records that producer's `TestNoListingRequestReadsMoreOnTheGenericPlan` run, the cut from 124 events to three, and the JSON filename-colon escape.
The producer Git object is absent locally: this is documented provenance, not restored or executed historical source.
The reader hashes and parses the same stored bytes, not a normalized payload, and requires one file rather than admitting a directory.
Other captures or transformed representations need their own reviewed byte/source binding; an unknown selector or mismatched binding exits 2.
With this admission it compares the historical producer's 15 fields and labels the ten after-only additions as not compared, without supplying zeros or claiming equality for those additions.
The after side still needs all 25 fields in every record.
It prints the heap and TOAST page counts without comparing them: those counts differed between two runs of the same build.

A pgx pool a daemon test opens holds four connections, unless `LEGION_TEST_PG_DSN` sets a size of its own (`pool_max_conns`), which it keeps.
pgx sizes a pool with no size of its own at the greater of 4 and the machine's CPU count, so on a large machine one test could ask for more connections than PostgreSQL's default 100 allow, and pass only on a small one.
`testdb.PoolBounded` gives a URL the pool keys `LEGION_TEST_PG_DSN` sets, or `pool_max_conns=4` (`testpool.PoolConns`) where it sets no size;
`testdb.Database`, `testpg`'s `Clone`, and the `testDSN` of `internal/daemon` and `internal/store` answer such URLs.
A URL that libpq, `pgx.Connect`, `psql`, a scratch Dispatch or another child process reads takes `testdb.PlainDatabase` or `testdb.DatabaseURL` instead, which hold none of pgxpool's keys even when `LEGION_TEST_PG_DSN` sets one:
`pgx.Connect` sends such a key to the server, which refuses it, `psql` refuses the URL, and Dispatch refuses a URL that sets `pool_max_conns`.

A pool a test builds itself takes its size from Envoy's public `testpool` package, which holds the same rule:
a `pool_max_conns` the DSN names wins, and `testpool.PoolConns` is the size where it names none.
Envoy's `storetest.URL` and a test's own temporary database name none.
`testdb.Outage` keeps the query of the DSN it is given, so its DSN names a size where the caller's does:
an Outage of `testDSN(t)` (`store/bound_outage_test.go`) or of `testdb.Database` carries the bounded size, which its pool keeps, and `testdb.Outage`'s on an unsized URL names none.
`testpool.ParseConfig` and `testpool.NewPool` apply the rule to a DSN, and `testpool.Size` to a configuration another factory parsed:
`owedwrite_test.go`'s pool, on an Outage of a literal unsized URL, takes the daemon store's `PoolConfig` for its dial hook, then `testpool.Size`.
A test that needs another size names it in the DSN or sets MaxConns itself.
`testpool` is a public package of the Envoy module, which the daemon imports through its replace, and imports only pgx and the standard library:
Envoy's `internal/testpg` imports testcontainers.

Every test helper that creates, drops, renames, migrates or seeds a Postgres database records that work as one span of `packages/envoy/testdbcost`.
It is a public package of the Envoy module, so the daemon module's tests import it as they import `testpool`.
It imports the standard library, `packages/envoy/migrationtime` and pgx's `pgconn`.
The typed `*pgconn.PgError` supplies a statement's SQLSTATE and the server's source location.
The record is opt-in: a span records only where `DATABASE_COST_DIR` names a directory, or else where `RUNNER_TEMP` is set, under `$RUNNER_TEMP/go-test-events/database-cost`.
With neither set, `testdbcost.Start` returns a nil span, its `End` does nothing, and no file is written.
A span sends no statement to any server.
Use constant helper labels and generated database names in spans, never a URL, DSN, host, password or error text.
A key, an attribute's name or a text value that holds `://` or `@` is written as `refused`.
Each test binary appends to a file of its own, `<GO_CPU_PARENT or none>-<pid>.jsonl`.
A binary that starts with the directory set writes an `open` line there before any test runs, and sets the `migrationtime` observer.

`apitest.SeedRoleDocumentAsFile` and direct `textversionstest.WriteDifferingSpecVector` calls each record one `seed` span.
Their `Database` and `Execer` interfaces expose no database name, so these spans have no database attribute and send no discovery SQL.
`WriteProductionShape` calls the vector write without another span because its outer seed span already includes that work.

`legiontest.joinTrees` records the existing `issues.parent_key` update and the full `legion_observations` transaction as one `seed` span with key `legiontest.joinTrees`.
`SeedOneTree` calls it after the `legiontest.Write` span ends, so the two spans do not overlap.

The seed spans in `deliverytest.Seed`, `openSmallCoverageCorpusOn`, `legionfacts.seedExec`, `legiontest.Write`, `legiontest.joinTrees`, `legiontest.WriteOneTreeCases` and `textversionstest`'s `SeedProject`, `SeedIssue`, `WriteIssue` and `WriteProductionShape` copy pool configuration for their `db` attribute only after `testdbcost.Start` returns a non-nil span.
The same guard applies to `migrateThrough` in the daemon's and Dispatch's store tests and to `storetest.migrateWithThisTreeOn`.
The updated direct `testdbcost.Migration` callers read a database name from a pool's or connection's configuration only where `testdbcost.Recording()` is true.
Otherwise they pass an empty name.
`buildPrioritiesReadCorpus` reads its one database name the same way and gives it to both its migrate and seed spans.
With recording on, each span keeps its database attribute; with recording off, these metadata lookups do not call `Config`.
The guards send no additional SQL and leave configuration reads needed for ordinary helper work unchanged.

A create or drop span runs each statement it records through `(*testdbcost.Span).Statement`, which returns the statement's error unchanged.
Each call adds one entry, in order, to the span's `attrs.statements` array: when the statement started (`stmt_start`) and, once it returned, its seconds (`stmt_seconds`), whether it succeeded (`created` in a create span, `dropped` in a drop span), and, where its error is a PostgreSQL error, its SQLSTATE and the server's source location (`sqlstate`, `pg_file`, `pg_line`, `pg_routine`), never the error's text.
A retried drop records one entry for each attempt, so a reader counts a span's statements from its entries and never reads the helper's `attempts` attribute as a count.
The span's line also holds `attrs.statement`: `ran` where a statement ran and `not run` where none did, as where the helper's admin connection failed first.
No entry's field is copied into a scalar attribute of the span.
An entry whose statement never returned, through a panic or a `runtime.Goexit`, holds its start and no outcome, which reads as unknown, never as `not run`.
Each module's `internal/textcheck` test `TestEveryDatabaseStatementRecordsItsOutcome` fails on each create and drop site whose statement runs outside a `Statement(` call of the span that records the site.

`testdbcost.Recording()` is true only where one of the two variables names a directory.
Work done only for the record runs only where it is true: each module's `testdb.ServerReading` and the launcher rig's readings connect to a server only then, so with the recorder off a reading sends no statement and takes no connection.

Dispatch's server-template build in `storetest/server_template.go` keeps one create span from before the create until the build is closed to connections, with `migrateWithThisTree`'s migrate span inside it.
Finding an existing template records a create span marked `reused`; the rename, invalid-template drop, unfinished-build drops and sweep drops each record separate spans.
A clone or filled-template create that must resolve a missing source ends its failed create span before resolving it, then starts another for the retry, so rebuilding the source counts as template work rather than clone work.

Each physical CREATE or DROP runs through the span's `Statement(func() error) error`.
The ordered `attrs.statements` array keeps every attempt apart from the helper's overall `error`.
An entry holds `stmt_start` (Unix wall-clock seconds) and, after return, `stmt_seconds` and `created` or `dropped` as a Boolean.
A returned `*pgconn.PgError` also supplies `sqlstate`, `pg_file`, `pg_line` and `pg_routine`, each only when present.
`pg_line` is the server's reported ereport start line.
A callback that never returns has no outcome; the reader keeps it unknown.
The span ends with `statement: "ran"` when entries exist, or `statement: "not run"` and an empty array otherwise.
The helper's `attempts` count is diagnostic and supplies no missing outcomes.

Each place that applies one migration reports it to `packages/envoy/migrationtime`: `packages/envoy/internal/pgmigrate`'s `Exec` and `ExecNonTransactional`, and `packages/daemon/internal/store`'s `apply`.
A report point asks `migrationtime.Observed()` first, and builds nothing where it answers false: only once it answers true does the point read the clock and build its report.
In `pgmigrate`, `Exec` defers its report and evaluates `tx.Conn()` for it, and `ExecNonTransactional` reports on the connection its caller passed.
The daemon's `apply` passes its pooled connection, and its `reportMigration` reads that connection's configuration (`conn.Conn().Config()`) only behind its own observer check.
Each report point reports once for each attempt that reaches it, so a retried lock timeout gives one report for each attempt, and a report's failure is the result of the migration's statements at that point, not of a later record or commit.
No production process sets an observer.
There a migration costs one atomic load and a nil check, allocates nothing and sends no statement, which `TestReportingAMigrationWithNoObserverAllocatesNothing` holds in `pgmigrate` and in the daemon's store.
A test binary that records spans writes each migration it applies as a `migrate` span of key `store`, whoever applies it.
A migration that a test applies by its own code, which no store reports, goes through `testdbcost.Migration`.
A test that starts a Postgres server of its own reads that server's checkpoint counters right after the server starts and again right before the test stops it (each module's `testdb.ServerReading`), so the databases the test makes there are put on that server.
Each such reading holds when it started and ended (`read_start`, `read_end`), set even where the read failed, and the server's version text (`Counters.ServerVersion`, `server_version`), which names its build.
Its server's identity comes from `testdbcost.IdentityQuery`, which reads the postmaster's start time as Unix seconds (`extract(epoch from pg_postmaster_start_time())::text`), so two sessions in two time zones give one run of a server one instance id (`TestInstanceIDIsTheSameUnderEverySessionTimeZone`).

Each successful counter reading consumed by the measurement reader needs `server_version_num`, the exact full `server_version`, `instance_id`, `system_identifier`, `source`, `stats_reset`, the typed counters and its WAL position.
The reader compares a build against the source-bound table, not against its major version.
The exact `server_version` is the result of `current_setting('server_version')`, not a guessed label.
The server identity uses a timezone-independent postmaster-start value.
Each reading also needs actual `read_start` and `read_end` in Unix wall-clock seconds around the reading itself.
For a wrapper service these fields live inside each `postgres` entry's `before` and `after` objects.
For an own-server span they live inside `attrs.reading`.
Neither the span's post-query `start` nor a duration such as `read_s` supplies either missing boundary.
An older own-server record without them remains an incomplete diagnostic record.

For real database work, a test that reads the spans its own helpers record takes `testdbcost.Divert(t)`, never a `t.Setenv` of `DATABASE_COST_DIR` alone.
Divert gives the test a directory of its own, and when the test ends it appends what was written there to the binary's file, so a shared template that the test happened to make first stays in the record.
Like `t.Setenv`, Divert is not for a parallel test.
`storetest`'s serial span test registers `testcleanup.Add(t, func() { WaitForDrops(t) })` after `Divert` and before database helpers.
Cleanups run last-in, first-out, so database cleanups start the background drops before the wait.
The wait finishes before Divert copies the completed spans and removes its directory.

A test of a deliberately unread stand-in server or a stubbed counter reader instead keeps its synthetic records in a private directory with `t.Setenv("DATABASE_COST_DIR", dir)`, never Divert.
Those records are not real server readings and must not be copied into the measurement record.
Spans for real database work still use Divert so that work remains in the record.

Each module's `internal/textcheck` inventories fail when a database site, a migration runner, a shared seed or a test-started server has no span or no reading: `TestEveryCreatedDatabaseIsRecorded`, `TestEveryDroppedDatabaseIsRecorded`, `TestEveryRenamedDatabaseIsRecorded`, `TestEveryShippedMigrationATestRunsIsTimed`, `TestEveryServerATestStartsIsRead`, and, in Envoy, `TestEverySharedSeedIsTimed`.
A database site is a string literal that opens a database creation, drop or rename.
A builder only returns a statement made from such a literal.
Each builder call is also a site.
A literal read as text, for example by `strings.Contains` or `fmt.Errorf`, is not a site.
In Envoy, this exclusion also covers builder calls used as text, and literals or builder calls used as bound statement parameters.
These parameters follow the SQL argument of `Exec`, `Query` or `QueryRow`.

Envoy's `siteDelegates` list currently contains only `internal/testpg/testdb.Drop` (`packages/envoy/internal/textcheck/database_sites_test.go`).
Each call of a listed function is a drop site of its caller, in any Go file of the module.
The inventory resolves calls through imports under any name, and bare calls inside the listed function's package.
A listed call remains a site even inside a text reader or a bound parameter.
The caller starts one drop span before it takes the admin connection and ends it with `Drop`'s error.
If the caller already holds that connection, its span brackets `Drop` itself.

The listed function must contain exactly one site of its listed kind and start no span.
This keeps each drop timed once.
An entry fails if its function is absent or no Go file calls it.

A helper's span changes no value, error, statement or order of the helper's database work, so the helper does the same work with the recorder set and unset.
`packages/envoy/testdbcost/setunset` proves that from a test in the helper's own package: `setunset.Run` runs the test again in two copies of its binary, one with `DATABASE_COST_DIR` naming a fresh directory and one with `DATABASE_COST_DIR` and `RUNNER_TEMP` empty, each with the package's database URLs pointing at a PostgreSQL wire-protocol proxy of the test's own.
The proxy records, for each connection in its order, the work the client asks of the server: the SQL text of each Query and each Parse; each Execute, with the SQL text of the statement its portal binds, each bound value with its format (a NULL apart from any value), the result formats and the row limit; each Bind the client never executes; each FunctionCall; and the length and SHA-256 of each COPY's data, whatever messages carried it.
A text value is written as a Go string literal; a binary value of 2, 4 or 8 bytes as the integer it holds; and any other binary value byte by byte in decimal, but for each run of eight or more printable ASCII bytes (0x20 to 0x7e), which is written as one Go string literal, so the text inside a binary value, such as an element of a `text[]` array, reads as a text value does and what is written gives back every byte.
Of a session the server refuses after authentication, which asks for no work (a whole startup message, then `AuthenticationOk`, one or more `ErrorResponse` and no `ReadyForQuery`, while the client sends nothing but password messages), the proxy records one record for each `ErrorResponse`, in order: the `database` and `user` values of the startup message and the error's SQLSTATE and message.
It keeps no other startup parameter and no other field, and reads an `ErrorResponse` only between `AuthenticationOk` and a `ReadyForQuery`, up to 64 KiB; any other connection that asks for no work is an empty sequence.
A statement prepared once and run again is recorded at each run with that run's values, so a helper's poll whose count the clock decides is a difference; only a wait of the scenario's own goes to the server itself (`setunset.Upstream`).
The scenario prints the helpers' values and errors through `setunset.Value`; the harness compares those lines exactly and compares the connections' record sequences as a sorted multiset, normalizing only generated names, hex suffixes, pids, timestamps and version-4 UUIDs, and omitting no record and collapsing no repetition.
It then requires the refused sessions' records, in the order the proxies accepted their connections, to be the same list in both modes; that order holds only where a scenario opens its refused sessions one after another, as every scenario does.
Only whole decimal occurrences of the child process's PID inside single-quoted SQL literals become `<pid>`.
Apostrophes in `--` and nested `/* … */` comments do not open literals, and the PID pass keeps every comment byte.
Comment markers inside quoted strings remain literal text, and a changed fixed comment still differs.
A version-4 UUID (8-4-4-4-12 lower-case hex digits whose 13th digit is 4 and 17th is 8, 9, a or b, with no letter or digit beside it) reads `<uuidN>`, N the order in which that UUID first appears in its connection, so a random id the server or a helper makes compares equal in the same places, while one id used twice still differs from two ids; a UUID of any other version, a name-based version 3 or 5 one among them, is compared as it is.
As each proxy closes, whether the copy passed or failed, Run logs one `setunset diag connection: mode=<mode> proxy=<n> <JSON>` line for each connection that proxy accepted, a connection that sent no statement among them: the code, class and length of each startup packet and whether it was read whole; whether the proxy dialed the server and forwarded the packet; the count of each type of frontend and backend message; the authentication status codes and whether AuthenticationOk and a ReadyForQuery came; and how each read, write and close ended, a short or malformed frame among them.
A line holds no message body, startup parameter, password, key or URL.
A refused session's line says `TrafficClass` `refused_after_authentication` and counts its records in `RecordCount`; every other connection that sent no statement has a `RecordCount` of 0.
The lines are observation only: the comparison does not read them, they take no connection or record out of it, and a line that shows an empty connection ended cleanly does not prove that connection harmless.
A scenario runs its steps one after another and waits for the drops each step started, so the admin pools run one statement at a time in one order in both copies.
A scenario outside Dispatch's `storetest` waits for that package's background drops with `storetest.WaitForDrops`, which returns once each drop's connection is back in the admin pool; a poll of `pg_database` does not, since the row goes at the drop's commit, before the connection is released.
Such a test, `TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset`, is in the `setunset_test.go` of each package below; the tests of `packages/envoy/testdbcost/setunset` itself check the harness, not a helper.
In `packages/daemon`: `cmd/legion`, `internal/admit`, `internal/daemon`, `internal/record`, `internal/testpg/testdb` and `internal/workflow`.
In `packages/envoy`: the broker's `internal/cipher/store` and `internal/cipher/store/storetest`; Dispatch's `api`, `api/apitest`, `delivery/deliverytest`, `embedqueue`, `graphstore/graphseedtest`, `legion/legiontest`, `legion/metrics`, `refs`, `store`, `store/storetest` and `textversions/textversionstest`, each under `internal/dispatch`; and `internal/pgmigrate/pgmigratetest`, `internal/testpg/testdb` and `loadtest`.
Each of these scenarios whose copies migrate through `pgmigrate` (Dispatch's `api/apitest`, `store`, `store/storetest`, `delivery/deliverytest`, `embedqueue`, `legion/metrics` and `textversions/textversionstest`, and the broker's `store/storetest`) migrates in both copies on a `clocktest` clock that nothing moves, set through `SetLockingClockForTest`, so the runner's lock watch never dials.
On the real clock the watch opens a connection of its own only once a statement outlasts its first tick (200 ms) and reads lock waits on it until the statement returns, so whether it dials, and what it reads, depends on timing, which the recorder moves.
`pgmigrate`'s own tests cover the watch instead (`TestACancelAfterTheLockWaitEndedIsNoLockTimeout`, `TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout`, `TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish`, `TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout` and `TestObserveNamesOnlyAHolderTheLatestReadingsSupport`).

Every pool that a set-and-unset scenario's copies open pings on every acquire in both copies: its `ShouldPing` answers true, set before `pgxpool.NewWithConfig` and before the pool's first acquire, so pgxpool's elapsed-idle predicate, which the recorder's timing moves, decides no ping in a copy.
A pool that a scenario's own body opens takes that policy directly, since the body runs only in a copy.
A pool that a harness or a helper opens, which ordinary tests open too, takes its harness's copy policy, which the harness's `Main` sets once from `setunset.InCopy`, the copy's own mark, before the harness's once-only initialization and `m.Run`, and never from the recorder's state.
The routes are the policy's for every route a scenario reaches.
Dispatch's `store` opens through `store.OpenConfiguredForTest(ctx, url, configure)`: the `api/apitest`, `legion/metrics` and `textversions/textversionstest` scenarios pass `store.PingEveryAcquireForTest`, the `delivery/deliverytest` and `embedqueue` scenarios configure their own stores the same way, and the store package's own openers take its harness's copy policy.
Dispatch's `storetest` sets its copy policy in `runPackage` (`storetest.SetCopyPolicy`) before template setup, so its admin pool, server template stores, `OpenFrom`, clone, `Fill` and template pools, and replacement `Fill` pools ping on every acquire, the first included.
Envoy's `testdb` opens an admin pool through `OpenAdminPoolConfiguredForTest(adminURL, configure)`, beside `OpenAdminPool`, which calls it with nil; its own scenario passes the always-true policy, and `DatabaseOn`'s callers take their harness's policy.
The broker's `store` takes the option `store.WithShouldPing` of `store.Open`, and the broker's `storetest` opens its admin pool through Envoy `testdb`'s configured opener with the policy its `Main` sets (`storetest.SetCopyPolicy`).
`testpool` opens through `NewPoolConfiguredForTest(ctx, dsn, configure)`, beside `NewPool`, which calls it with nil, and `loadtest`'s loop pool takes a configure function from its test.
The daemon's `store` opens through `OpenConfiguredForTest` and `PoolConfigConfiguredForTest`, beside `Open` and `PoolConfig`, applying the function after the store's own settings and before the pool opens; `testpg.Main` sets the package's copy policy (`testpg.CopyPolicy`) before it prepares the template, and `testdb.Template`'s admin pool, `testpg`'s `Clone`, `ClonePool` and `CloneStore` and the daemon helpers that a scenario reaches open through these routes with it.

Each module's `internal/textcheck` test `TestEveryRecorderScenarioIsListedWithThePoolsItOpens` lists every `setunset.Run` scenario of the module against its inventory, follows each scenario's calls by name, and fails on each `pgxpool.New` or `pgxpool.NewWithConfig` it reaches outside a route that passes the copy policy.
It exempts only a pool on `setunset.Upstream`, which the comparison does not observe, and a call that the walk by name reaches and no scenario runs, each named with its reason.
Each route's `TestTheCopyPolicyReachesThePool` opens a pool through the route with the copy policy and checks that its `ShouldPing` answers true, and that with no policy the pool keeps the policy it had before.
Each harness's `TestTheCopyPolicyIsSetOnceBeforeTheHarnessStarts` checks that its setter refuses a second call and a call after the harness has started.
Outside the comparison copies every pool keeps its prior policy: a nil `ShouldPing` stays nil, and the daemon store's own, which pings a connection where `afterAcquireOf(ctx) == nil && params.IdleDuration > pingAfterIdle`, stays as it is.
Every ping remains in the wire comparison, including `store.Open`'s explicit ping.
The existing missing-ping comparator control remains.
The real-pool check must disable acquire pings in only one copy.
Both children must pass, and the parent comparator must reject the resulting wire difference.

Dispatch's `store` also has two isolated helper-level comparator witnesses in `setunset_test.go`.
`TestTheTemplateBuildReturnsTheSameSchemaWithTheRecorderSetAndUnset` builds one template of its own through both migrations of `ladderTestSet`, with the same unmoved clock, and reads its completed product through a copy.
It prints the schema, ordered migration versions, relations, columns and constraints, and no later migration or rung build consumes that product.
So a lost final migration record in an otherwise copyable template differs as a value, rather than failing a later migration before the comparator.
`TestTheTemplateDropsReturnTheSameErrorsWithTheRecorderSetAndUnset` calls its own ladder's `dropAll` inside `Run`, not only after the child's tests in `TestMain`.
Its upstream observer marks the owned database `IS_TEMPLATE true`, so the real drop returns SQLSTATE `42809`, and the scenario prints the full normalized returned error and the database's existence and template mark.
It clears the mark, calls `dropAll` again and prints the successful drop's error and catalog state.
Cleanup clears the mark and drops the known created name even after an earlier failure; neither cleanup depends on a printed product or returned error.
These witnesses keep the existing comparison of every value, statement and connection, empty connections included.
Their prepared statement and product/error faults count only when both children pass and the comparator reports the intended difference; a child's setup or copy failure is no proof.
Dispatch's `store/storetest` scenario builds a server template under a scheme of its own with the real `migrateWithThisTree`, drops a planted unfinished build, sweeps an unheld template, and finds the completed template from another connection.
Its migration wrapper waits for the migration's sessions to end through `setunset.Upstream`, so `endSessionsOn` sees no lingering client in either copy.
It plants those databases, clones the built template and drops its scheme's databases with the server-template rows' helpers `createRowDatabase`, `cloneRowTemplate` and `dropDatabases`, on its connection to the server itself, which the comparison does not read.
`TestTheRowHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset`, in the same package's `setunset_rows_test.go`, runs those three helpers on connections through the proxy instead, under a prefix of its own.
Each call runs under `failuresOf`, which takes each `Errorf` and the `Fatalf` the helper reports through its `testing.TB` as values, so none of them fails the copy.
So the refused create of a name already there (42P04), the clone of a database that is not there (3D000) and the drop of the connection's own database (55006) are compared with the text of their errors, apart from generated names.
The scenario prints the name `cloneRowTemplate` answers beside the clones its prefix lists, and reads and drops the clone through the listed names alone, so a changed name differs as a value rather than as a later step that fails.
Its one wait, until the backend that gave the template its table has ended before the clone, goes to the server itself through `setunset.Upstream`.
In Dispatch's `store/storetest` scenario, the check of its filled template for a session the Fill left open (`noSessionLeftOpen`) reads the template's sessions once in each copy.
Before `fillThroughStore` returns, each connection it records has written its Terminate and read its socket, sending nothing, until the server closed it (`awaitSessionEnd`), and a backend closes its socket only after it has left `pg_stat_activity`.
That wait is bounded by 15 s, the bound pgx's own close used, under every `-timeout`, `-timeout 0` included: a connection the server has not closed by then fails the Fill, naming the connection (`TestAFillCloseThatTheServerNeverEndsFailsWithinItsBound`).
So the check's poll, kept for a connection whose wait gave up, finds none of those backends on its first look, however slowly the server ends them.
Neither row-helper scenario reaches the failure of a helper's turn of JIT off after a create that succeeded.
The broker's scenario plants an unfinished build before its ordinary build-and-reuse steps.
`TestTheTemplateDropReturnsTheSameFailureAndLeavesTheSameBuildWithTheRecorderSetAndUnset` keeps its session of another login on a leftover build, but marks that owned database `IS_TEMPLATE true` through its upstream observer before the helper runs.
Postgres refuses the first real drop with SQLSTATE `42809`, which `testdb.Drop` returns without retrying; each copy asserts that code and the leftover's existence.
The scenario still compares the full returned error text, every statement and every connection, then releases the session, clears the mark and requires the rebuild to succeed with the leftover gone.
Its cleanup clears the mark and drops any leftover even when setup or the helper fails.
It no longer covers the `55006` retry-and-give-up path.
An assertion that fails inside a scenario's copy is a failure of that test, not proof that the comparator found a value or statement difference.
The `api/apitest` scenario runs `SeedRoleDocumentAsFile` after migrating its own database and seeding an issue.
It uses the returned id to read and compare the artifact and its first version's persisted values, and requires the helper's seed span.
The `textversions/textversionstest` scenario directly calls `WriteDifferingSpecVector` after `WriteIssue` and compares its first spec version's vector before and after.
It checks that only the first lexeme was deleted and requires the `seed textversionstest.WriteDifferingSpecVector` span.
The `textversions/textversionstest` scenario also writes `WriteProductionShape` at its minimum scale in a separate database; its writes record one seed span.
The `graphstore/graphseedtest` scenario runs `SeedAuthorOnly` and `SeedSupertags` on new and existing rows, prints the nodes and tuples, and compares their errors from a bad second node and a read-only transaction.
Their seed spans take the known database from the caller's transaction without sending a statement, and copy its connection configuration only with the recorder set.
The scenario in `internal/dispatch/api` undoes the search migrations `20261101182447` and `20261101182454` and applies their shipped files again through `applyStoreMigration`, then copies rows stamped with fixed times and runs the shipped newest-event fill, `20261125144002`, through `fillNewestEventPairs`.
`buildPrioritiesReadCorpus` is not in it: it stamps the rows it copies with the time it runs and records how long its build took, so its COPY data and that time can differ between two runs whatever the recorder does.
Each of its seven native callers proves it instead, in a defect proof of its own that keeps the full corpus and every assertion of the test: `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, `TestThePrioritiesReadKeepsItsPlansWithAProjectNamed`, `TestThePrioritiesReadAnswersAsTheMergeBaseAnswers`, `TestThePrioritiesReadWalksIssuesOnceOnTheCorpus`, `TestAnAppendWaitsAtMostOneFillBatchWithThePairStored`, `TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns` and `TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill`.
A span therefore reads nothing from the server for itself, not even the size of the database it made (`pg_database_size`), which only the copy with the recorder set would send.

A scratch Dispatch that a daemon test starts runs `cmd/dispatch`, a program that links no `testdbcost`, so the migrations of its boot write no span.
Its first start (`scratchDispatch.start` in `packages/daemon/internal/daemon`) records one span of the test process instead: kind `migrate`, key `daemon scratch dispatch` and `process=child`, from just before the launch until `GET /api/v1` answers 200.
The span holds the child's boot, its migration of the empty database included.
A restart records no span, and `TestAScratchDispatchsFirstStartIsOneSpanAndARestartIsNone` holds both.
`.github/scripts/database_cost.py` counts that span as a scratch boot, apart from the migrations.
The helper sets `readyObserved` when `GET /api/v1` answers 200.
That flag stays true across stops and restarts.
Only a recorded first start captures the readiness time in `ready`.
With recording off, `ready` stays zero.
The set-and-unset scenario prints `readyObserved` after each start, so both copies report readiness without depending on timestamp collection.

In CI, every job that runs a database-using Go package runs each test binary through `.github/scripts/go-cpu-exec.py` ([the CPU rule](the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary)).
For a test binary whose environment names a Postgres server, the wrapper runs `pg-counters` (`packages/envoy/testdbcost/pgcounters`) before the binary starts and after it ends, and keeps each server's checkpoint counters, version text (`server_version`) and WAL insertion position (`wal_insert_lsn`, from `pg_current_wal_insert_lsn()`) from both readings in the binary's row, with when each reading started and ended (`read_start`, `read_end`), since a reading lies outside the binary's window.
A test binary whose environment names no server gets `postgres: []`, which `database_cost.py` reads as observed with no server, while a row with a `pid` and no `postgres` key reads `not read: no reading recorded`, and a row from before the wrapper wrote the reading times reads `not read` for them.
Those counters and that log belong to the server, not to the binary: every binary that runs on that server at the same time moves them.
So a row's two readings give what the server did over the counter envelope, which begins before the binary and ends after it.
`database_cost.py` shows those actual read windows beside the binary window and the count of other binaries on each server.
It sums a server's observations only across established disjoint counter windows.
Each CI job with a Postgres service also reads that service right before its first test and right after its last (`.github/scripts/pg-service-readings.py`), and `database_cost.py` shows the bytes of log between the two as the job's own service log, which it adds to no binary's window.
A reading with no WAL position, as every reading from before the readers took it, a reading of another run of the server and a position that went back are `not read`, never 0.
The checkpoints it does add up are the ones the spans request: two for each create that copies a database by file copy and succeeds, which opens a database's lifetime whatever the helper did after it, none for one whose span's `strategy` attribute is `wal_log`, and one for each drop that succeeds and ends a database's lifetime.
A create span with no `strategy` attribute is a file copy, since every helper's create names `strategy file_copy` (the rule above).
Each statement outcome is read independently of a helper's later failure.
A failed create or drop counts zero only where its SQLSTATE and source location (`pg_file`, `pg_line`, `pg_routine`) exactly match an established pre-checkpoint site in `.github/scripts/database_cost_pg_sites.json`, on an accepted recorded or explicitly mapped build.
The verified `dbcommands.c` source blob is `5eb6caffe6d1aaadc60ce0efb40eb41d50df2302` for the supported PostgreSQL packages 18.6-1.pgdg12+2 and 18.7-1.pgdg13+5.
Unknown outcomes, locations, builds or strategies remain labelled gaps that refuse measurement credit.
Other binaries' request figures are finite L–U bounds over union windows, not their overlapping-binary count.
The first phase covers API race leg 3 alone; the seed phase uses seed-operation unions, and the migration phase includes complete tests with attributed setup and cleanup.
Work outside a phase has its own table and remains in the complete package record.

`database_cost.py` has four commands.
`collect` downloads one attempt of a CI run through `gh`: its jobs, each job's `go-test-events-<job id>` artifact and the job logs it reads.
`report` writes `database-cost.md` from what `collect` wrote, and `check` builds the document again from the same inputs and fails on each figure or row that differs.
The users file is the output of `.github/scripts/database-users.sh --rule` at the measured head, each line a package's directory and the rule that lists it (`deps`, `name` or `both`); `report` writes its SHA-256 and that head into the method section, and `check` refuses a users file of another digest.
A figure counts only on complete evidence.
Each job whose workflow plan runs a listed package must be a measurement, status `completed` and conclusion `success`, whose artifact holds every event file, wrapper row, span file and own-server reading its plan expects, and a job that is not a measurement is named with its status and conclusion and gives no time.
An execution that ran no test binary, a cached one, one of `[no test files]` or a failed build, gives no time.
The method's facts come from the runs, never from fixed text: each run's event, head and attempt, and each measured job's workload, cache restore outcome (an exact hit, a hit on a fallback key, or a miss) and test population, which `check` computes again and fails on where they differ.
A cut (`report --cut`) compares, on each side, the slower of that side's runs, and refuses runs that did not merge their heads into one `main` commit.
A cut's times are diagnostic: the document gives them with their runs, or says that no run measured the cut, no figure fails `check`, and no run is started only to make one.
For a cut `--wal-trial` names, each run needs every binary window of the cut's package and a valid own-service log where applicable.
When the workflow and job both resolve and give the job no Postgres service, its service total is `not applicable`: the table names the workflow file and job and leaves the WAL value blank, never 0.
Every binary window still needs its server's WAL readings, including for a job with no own Postgres service.
An unresolved workflow or job does not establish inapplicability, so missing service readings still fail `check`.
A job with its own Postgres service still needs valid service readings.
This preserves historical missing readings and failed runs as incomplete diagnostics.
`kept` compares one package's tests in one job between the two sides of a cut: each occurrence of each test and subtest, and its result, in every run.
It fails on a lost occurrence, a new skip or failure, or a changed result, and a cut that lost a test is not a measurement.
The headers of `database_cost.py` and `list_corpus_census.py` give their inputs, and `.github/scripts/database_cost.test.sh` tests both.
Before/after timing figures, including whole-suite trial sums, are diagnosis and decide no merge.
The reader still refuses incomplete evidence and lost-test comparisons.

A test that needs one of envoy's binaries takes it from
`packages/daemon/internal/testbuild`'s `EnvoyBinary`, which builds each command once per test
process and removes the directory when `testbuild.Main` ends the run.

A test that needs the Envoy listener production runs, rather than the checkout's, takes `packages/daemon/internal/testenvoy`'s `Start` with the binary `testenvoy.PinnedBinary` answers:
the listener `scripts/e2e/lib/live-rig.sh` builds from the commit `pinned.go` names.
`PinnedBinary` refuses a binary whose Go build information names another commit or a modified tree, and skips the test where the script named none.
The package's own tests run the checkout's listener (`testbuild.EnvoyBinary(t, "./cmd/listener")`), since they hold the helper and not a release.
`packages/daemon/internal/daemon/RIG.md` says how a live proof runs on the rig that starts it.

A test changes no server setting (`fsync`, `full_page_writes`, `max_wal_size`): the server `DISPATCH_TEST_DATABASE_URL` names can hold other databases, such as the local Dispatch's on `packages/envoy/scripts/dev-postgres.sh`'s container.
`storetest`'s `TestTheHarnessChangesNoSettingOfTheServer` holds the harness to that from its first statement.
The serial parent clears `DISPATCH_TEST_DATABASE_URL` before calling `internal/testpg.URL`, so the helper starts a private server with CI's Postgres image and registers its cleanup.
Both snapshots use that server after its startup and preload setup, and only the marked copy receives its URL, through `testwait.RunChild`'s environment argument.
Other test binaries keep their configured server URLs, not this private server's.
The parent starts a copy of its own test binary under the rule of [a Go test that starts a copy of its own test binary](a-go-test-that-starts-a-copy-of-its-own-test-binary.md), and reads every server and database setting before the copy starts and after it has exited.
The copy builds a server template under a fresh scheme with the real migrations, clones it, makes `Empty`, a filled template and its clone, and drops every database it made.
