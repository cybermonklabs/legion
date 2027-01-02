# A database a Go test creates

A Go test that creates a Postgres database writes `create database … strategy file_copy`, as `packages/envoy/internal/dispatch/store/storetest` and each module's `internal/testpg/testdb` do.
Without it, PostgreSQL 15 and later copy the source database through the write-ahead log, every page of it:
4.4 MB of log for an empty database made from `template1`, and 6.4 MB for a clone of Dispatch's migrated template, which made one run of the `api` and `docs` packages write 16 GiB of log.
A file copy writes a few hundred bytes.
`storetest`'s own test fails when a clone writes more than a hundredth of its template's size.

The same test then runs `testdb.WithoutJIT(name)` on the database it made (`alter database … set
jit = off`; `internal/testpg/testdb` in each module), so every session on it starts with JIT off, as production's database does:
Dispatch runs on Cloud SQL, which does not support PostgreSQL's LLVM JIT (https://cloud.google.com/sql/docs/postgres/features, "Unsupported features"), and CI's Postgres image runs with `jit = on`.
Under it a statement whose estimate passes `jit_above_cost` compiles before it runs:
in `internal/dispatch/refs` one oracle statement spent 445-475 ms of each 453-564 ms run compiling, 200 times a run.
The setting is the database's, and a clone does not copy its template's, so each database takes it when it is made, a template included.
`TestEveryDatabaseRunsWithoutJIT` (Dispatch's `storetest`, the daemon's `testpg`) reads `jit = off` from the source `database` on each kind of database those harnesses hand out.

In Envoy, `internal/testpg`'s `URL` makes a test's database on the server that `DISPATCH_TEST_DATABASE_URL` names, and fails the test where the variable is unset.
A test that already holds a server's URL makes its database with `internal/testpg/testdb`'s `DatabaseOn`.

A test that needs the schema takes a clone of a template its package migrated once, rather than running the migrations itself:
`packages/daemon/internal/testpg`'s `Clone` answers the clone's URL, `ClonePool` an open `pgxpool` on it and `CloneStore` the opened store, each dropped when the test ends, and the package's `TestMain` is `testpg.Main("<prefix>", m.Run)`, which drops the template when the run ends and composes with the `TestMain` a package already has (`testpg.Main(prefix, func() int { return testnats.Main(m) })`).
`packages/envoy/internal/dispatch/store/storetest`'s `Open` gives each test a clone of Dispatch's schema in the same way, but the template it clones is the server's, not the package's (below).
Before that clone is dropped, `Open` reads which kinds of nodes and links the test left in it, and fails the test for each kind that `packages/envoy/internal/dispatch/statements/kinds.txt` does not name.
A node's type goes with the kind that the type's line gives there: a document has the kind `artifact` and the type `document`, and the test fails for any other pair.
A kind that a test invents begins with `invented_`.
The broker's `packages/envoy/internal/cipher/store/storetest` (`URL`, `Open`) copies a template that is the server's too: one per login, migration set and recorded applied texts, named `broker_template_<digest>_<login key>` (the login key is 12 hex digits of the SHA-256 of the login's name), owned by that login and made once under an advisory lock taken in the server's `postgres` database.
Every broker test binary of a run, and of every later run with the same migrations and recorded texts on that server as that login, copies it, so no binary owns it.
It is the login's because Postgres copies a database only for its owner, a superuser, or where the database is marked a template, and a copy keeps its template's owner of schema and tables:
another login's template would refuse the copy, or hand it a schema and tables that login owns.
It differs from Dispatch's in two ways.
Nothing drops it, where a process that builds Dispatch's Open template drops each other `dispatch_shared_v1_` template of its login that no running process holds, and never a `broker_template_` one (below).
A test drops its own copy in its own cleanup (`testdb.AdminPool.DatabaseOn`) and waits for that drop's checkpoint, since no broker package has a `TestMain` that would wait for drops left running.
The broker harness owns one admin pool of up to four connections per test binary for `BROKER_TEST_DATABASE_URL` because that login and database outlive the binary.
Calls to `testdb.DatabaseOn` always use direct connections so they cannot keep a temporary login or admin database open after its test.
CI gives each job a server of its own; on a server that outlives runs, as a dev box's does, each login, set of migrations and recorded applied texts leaves one broker template.
The name does not cover other changes to how `Migrate` applies the files, so such a change reuses the template the earlier code built.
`drop database broker_template_<digest>_<login key>` makes the next run build it again, and the `broker_test_<hex>` copies a killed test binary left are dropped the same way when no run is going.
`testdb.Database` is still there for a test that wants an empty database:
`internal/record`'s own tests apply part of the migration set by hand and assert what `Migrate` then returns, which a migrated clone would not let them do.
`internal/store` cannot import `internal/testpg`, which imports it.
Both use `packages/daemon/internal/testpg/testdb.Template`, which migrates once, makes separate file-copy clones and waits for every drop:
`testpg.Main` supplies the daemon's migration for the packages that clone through `testpg`, and `internal/store`'s own `TestMain` supplies it for the store's tests.
The store's `migratedStore` takes a clone of that migrated schema.
Its `emptyStore` makes an empty database and runs no migration, for the migration, upgrade and rollback tests.
For a historical fixture, `migrateThrough` passes the whole migration prefix to the runner, so it reads recorded versions once and still runs each missing migration in its own transaction.
`bazel test //packages/daemon/internal/store:store_test` runs all Store shards.
`:store_test_shard_1` runs the first shard.
`testdb` imports no package of the module except `internal/testwait`.
A panic, timeout or kill can leave `legion_store_test_template_<hex>` and pending clones behind.
After the test binary stops, remove each leftover with `drop database <name> with (force)`.
Each of those tests runs beside the others on databases and pools of its own, four at a time unless the command line names a `-parallel` (`storeTestParallelism`).
A pool writes its refusals, and `Transact`'s lines about a commit over that `*Pool` itself, to its own log (`Pool.log`), so a test reads its own lines there (`captureLog`) and never swaps the default logger.
`Transact`'s lines about a commit over any other `TxPool`, a test's wrapper of a `*Pool` included, go to the default logger.
`internal/daemon`'s tests boot daemons, which migrate the database they are given:
each test's daemons write in a clone of the package's template (`testDSN`), so a boot there finds the schema in place, and the tests run beside each other on databases of their own.
So do `internal/workflow`'s, each driving its engine over a clone of its own (`migratedPool`), four at a time unless the command line names a `-parallel` (`workflowTestParallelism`).

Each clone `testdb.Template` hands out also runs `testdb.GenericPlans(name)` (`alter database … set plan_cache_mode = force_generic_plan`), so each session on it plans a statement it prepares once, generically.
PostgreSQL's default plans each of a session's first five runs of a prepared statement for its values; a daemon's pool keeps its connections for hours, but a test reaches each clone through new connections, and the record's read of an issue takes 2 to 6 ms to plan and under 2 ms to run.
A test that reads the choice Postgres makes itself sets `plan_cache_mode = auto` in its own transaction (`internal/record`'s `TestTheListOfOneIssuesDueRowsReusesAGenericPlanThatReadsByItsIssue`), and `pgplan` sets the plan form it measures.
`internal/testpg`'s `TestEveryCloneRunsGenericPlans` reads the setting from the source `database` on a clone.

A clone copies the template's files between two checkpoints, which took about 80 ms of each of `internal/admit`'s 1,993 clones on a 4-CPU Postgres.
So two spare makers (`testdb.Template`'s `makeSpares`) each make a clone of `Main`'s prefix ahead of the test that asks for one, on the admin connections no drop holds, and `Main` drops the spares they hold when the run ends; a clone of another prefix is made when it is asked for.

A scratch Dispatch that `internal/daemon`'s tests start from this process's build starts on a file copy of one template database, with JIT off, at a URL of `testdb.DatabaseURL` with no pgxpool key, because a child process reads it (`scratchDispatchClone`).
`envoy-dispatch migrate` on an empty database runs Dispatch's newest migration baseline and then each migration file the baseline does not name, before the server starts.
The template's build deletes the `duty_passes` rows its boot wrote, so a copy's periodic duties run at its boot as a fresh database's do.
It deletes the `duty_holds` rows too: its Dispatch can be stopped while it takes a hold, and a copy that kept the row would wait until that hold runs out.
A build that fails fails its test and every later test that asks for the template, with its error, and no test falls back to an empty database.
A scratch Dispatch of an archived checkout's binary still gets an empty database (`testdb.PlainDatabase`), since that binary migrates the schema of another build.
The package's `TestMain` drops the template (`scratchDispatchTemplateMain`), and a drop that fails makes the run fail.
Under Bazel's `postgres_dispatch` service, the copies come from the migrated template that the service already holds, so the process boots no Dispatch to make a template and drops none.
A killed run can leave `dispatch_scratch_template_<hex>` and `dispatch_scratch_test_<hex>` databases behind: drop each with `drop database <name> with (force)` when no run is going.

Dispatch's store package cannot import `storetest`, which imports it, and its migration tests each need the schema as it stood at some earlier version.
Its own tests take `openMigratedTestStore(t, version)` (`store_test.go`):
a file copy of a template migrated through that version, and `openTestStore(t)` is the copy of the newest one.
For an earlier version, `templateLadder` builds one template from the nearest earlier template it has, unless that template predates a shipped baseline that the requested version includes.
Without a template at or above that baseline, it runs the baseline and the uncovered migrations through the requested version.
It records the applied checksums that a file-by-file run of the test fixture would record, rather than keeping the baseline's pinned checksums.
The template of the newest version belongs to the server, as `Open`'s does (below), and is named `dispatch_store_v1_<16 hex>_<12 hex>`.
`storetest.ServerTemplate` finds or makes it for the first test that asks, and each test process of that login copies the same one, also where each test runs in a process of its own.
Each copy looks for the template again, so one that a sweep dropped after this process lost its hold is made again.
`migrateHeadTemplate` makes it: `Store.Migrate`, so the production baseline supplies the old schema in one step, and the search indexes.
`server_template_test.go`, a file of the external test package `store_test`, gives the store's tests that function, since they cannot import `storetest`.
A template at an earlier version and the down-file walk apply the baseline and then individual migrations.
The package's `TestMain` drops the templates of earlier versions by `testdb.TeardownDeadline` counted from the tests' start, and fails the run on a drop error.
A test that moves its copy further forward applies only the migrations past its version (`migrateAbove`), not the whole history again, and a test that only needs a schema takes a copy rather than running `Migrate` on an empty database, which only the tests of the runner itself do, and one test that needs an empty database.
The down-file walk clones the template at the preceding version when it starts or recovers from a failed rollback.
After a successful rollback it keeps the same copy, so the next migration can detect changes to data that a schema dump cannot see.
`TestTheMigrationsKeepTheVersionOfABtreeGinCreatedBeforeThem` creates the extension btree_gin at version 1.0 before any migration runs, and its subject is that every migration then keeps that version.
Each copy is made through `testdb.DatabaseOn`, which bounds its connections and cleanup, and its pool closes through the shared wait (`testwait.Returns`), so a connection left in use fails the test by name rather than hanging the binary.

Every top-level test of the store package calls `t.Parallel()` as its first statement, or gives its reason in `//nolint:paralleltest // <reason>` immediately above its `func` line, below any doc comment: the default logger it swaps, a package variable it writes, a value of the process that every owner lock writes and it reads (the mode `lastOwnerLockMode` reads), the process's heap it measures, or a wall-clock bound it holds.
When `paralleltest` recognizes a `t.Setenv` or `t.Chdir` call, it exempts the test; keep its plain `// Not parallel:` reason inside the body without a directive.
`.golangci.yml` enables `paralleltest` with `ignore-missing-subtests: true` and `nolintlint` with `require-explanation: true` to check top-level parallel calls and require reasons on suppressions.
Eight run at once (`storeTestParallelism`).

A timer of the store's own code that a test waits past runs on a clock the test sets to a `clocktest.Fake` and moves: the store's clock or the clock a health probe is given (`HealthyOn`, `HealthyOnBy`).
The store's clock is the Clock of `Store.locking`, which pgmigrate reads itself (a nil Clock as `clock.Real()`) and which `clk()` reads the same way for `pollSessionKey`'s pause, the held time that a BM25 counts fill batch and a search items worker batch answer, and the step's index builds alone.
On it run the runner's pause between two attempts, its lock watch, the bounds of a holder's diagnosis, `pollSessionKey`'s pause between two tries of the migration key, the time that a BM25 counts fill batch and a search items worker batch answer they held the shared lock (`fillBM25CountsBatch`, `drainSearchItemsQueueBatch`), and the time each small marked build of a run spends of the step's index build budget, with the remainder it reads right before the build's statement (`buildUnderBudget`); the `statement_timeout` that remainder sets runs on the server's clock.
No test waits out the key's pauses on the real clock.
Where several runners wait for the key at once, the test moves the fake past their pauses only while no session holds the key (`receiveEveryRunnerMovingPastTheKeyPauses`): the holder's bound on the restore of a failed concurrent build's settings runs on the same clock, and a move past it ends the restore and fails the boot; a migration that succeeded restores with no bound.
The store's runner runs under one lock discipline (`Store.locking`, a `pgmigrate.Locking` of the store's clock, its lock timeout and its index build lock timeout), whose zero value every store `Open` returns keeps; a test gives the one store it runs a shorter lock timeout only where no verdict depends on how short it is, and a test whose verdict depends on it, one that reads that a wait lasted the timeout before it gave up, keeps production's 5 s.
No verdict puts an upper bound on the wall-clock span around a cut of the run's budget: the package bounds each step from that cut on its own, and `deadlineCleanup`, which sums those bounds, counts one cutting reading, the one that cancels the wait; the attempt's rollback comes on top, as its doc says, and so does each cutting reading that fails before the one that cancels, its dial included, and, under `pgmigrate.Locking.GiveWayTo`, which every store's run sets, a reading the stop finds in flight, which runs to its row within `deadlineCancelTimeout` so that it logs each session it cancelled, so the span a test measures around them is the machine's.
What ended a wait is read from the error instead (`pgmigrate.LockTimeoutError.RunDeadline`, which `Exec` sets only for SQLSTATE 57014 after the watch sent its cancel), and the only span a verdict reads around the cut is a lower bound, which load only makes longer.
A time the database judges, such as an expiry or a stamp of `now()`, is read off the database's clock (`select clock_timestamp()`), never off the test process's.
A window the database judges in a statement, such as a DPoP proof's record, is checked at an instant the test reads once off that clock and names to the store (`judgeAt` of `DPoPProofs`, nil in every deployment), 1 s inside and 1 s past its cutoff; and beside those rows, with `judgeAt` nil, against that clock as it read around the call (`judgedAroundTheCall`): each try stages the cutoff a span past the clock, reads the clock just before and just after the call, and asserts the inside verdict where that bracket ends before the cutoff, the outside verdict where it begins at or past it, and nothing where it straddles it, until both are asserted.
The outside tries stage a span of zero, which the bracket begins past on any machine; the inside tries start at 10 ms and double after each try that does not reach the inside verdict, up to a minute.
A slow machine changes which verdict a try asserts, never whether it holds.
A statement that judges later than the database's clock by the span that reached the inside verdict, a minute at most, fails the row on any machine, and one that judges earlier by more than the time from the staging to the call fails it too: either way the row catches a shift of a minute wherever the call starts within a minute of the staging.

`storetest`'s `Open` clones a template that belongs to the Postgres server, not to one test binary.
The server keeps one such template for each set of migrations and each login, named `dispatch_shared_v1_<16 hex>_<12 hex>`.
The first 16 hex digits come from the embedded migration files (`storetest.MigrationsDigest`), from the steps that `storetest` adds outside them (`templateForm`), and from the checksum that the runner records as applied for each version (`recordedTexts`, read from `store.EmbeddedMigrations`).
The last 12 hex digits come from the login.
Only the owner of a database, or a superuser, can copy a database that is not marked as a template, so each login makes and copies its own.
Every test process of that login on that server clones the same template.
Like a booted server's database, that template holds the `text_trees` partition of this build's display-tree version, so two first stores at that version in a clone of it never race to make it.
A database from `OpenFrom`, or a test that raises the version, starts without it.
A test of a boot or a store that finds no such partition removes it from its own database with `storetest.DropTextTreePartition`.

`storetest.Main` and `storetest.Run` find or make Open's template in `TestMain`, before the first test, where `DISPATCH_TEST_DATABASE_URL` is set and the run is not `go test -list`.
So the first test of a package that opens a database pays for one clone only.
When each test binary made a template of its own, that first test paid 3.8 to 8.5 s for it in CI's envoy-go job.
Each binary writes one line to stderr for the template: `storetest: Open's template <name> on <host:port> found in <d>`, `… made in <d>`, or `storetest: Open's template on <host:port> could not be made after <d>: <error>`.
A template that cannot be made does not stop the binary, and each test that asks for it fails with the error.
A run of one test by name looks for the template even if the test opens no database, unless its `TestMain` or the test runner requests lazy templates.
The listener's `TestMain` requests lazy templates so parts that open no database build no template.
The reference excerpt comparisons clone a solo starting schema by the executable's content, so identical builds share migration work, not test writes.

Under Bazel's `postgres_dispatch` and `postgres_large` services (`DISPATCH_TEST_BAZEL_TEMPLATE=1`) the server already holds the template ([how it is made](bazel-test-services.md)), so what follows about a process that makes or drops a server template does not apply.
There a run that finds no template of its own digest, closed to connections, fails before its first test, a lazy suite too, and never makes one; `go test -list` skips the check.

A process that finds the template uses it at once.
A process that does not find it takes the build lock, an exclusive advisory lock, in the server's `postgres` database, whatever database the URL names.
It then looks again, so two processes that start together make the template once.
The process that makes it builds it under a temporary name, migrates it, closes it to connections and then renames it, so a database of the template's name is always complete.
Each test process keeps two connections to the server's `postgres` database for its whole run: its template connection (`application_name` `storetest template <pid>`) and its owner connection (`storetest owner <pid>`, below); and one more while the sweep it starts as it opens its admin pool runs (`storetest sweep <pid>`, below).
On the template connection it keeps the hold: a shared advisory lock on the template it uses.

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

The template's name covers the text that the runner records as applied for each version, but not the rest of the Go code of the migration runner (`prepareVersionTableWith`, `pgmigrate`).
After another change to the runner that leaves the migration files, `templateForm` and those recorded texts as they are, a run on a server that outlives runs finds the template that the old runner built, and uses it.
The same is true of the store package's template (`dispatch_store_v1_`): its name follows neither the Go code of `Store.Migrate` and `BuildSearchIndexes` nor whether the server loads `pg_textsearch`.
On such a server, drop that template by hand when no run is going: `drop database <name> with (force)`, with the name in the binary's `found` line.
The next run then makes it again with the new runner.
Each private test database (`dispatch_test_run_<run>_<16 hex>`) and each template of a binary's own (`dispatch_template_run_<run>_<16 hex>`: `OpenFrom`'s, each `Filled`'s and each `Built`'s) that `storetest` makes carries its binary's 16-hex run.
Before the first of them exists, the binary opens its owner connection to the server's `postgres` database and takes on it a session advisory lock keyed by the run (`claimRun`), which it holds while it runs.
The owner connection sets its own `idle_session_timeout` and `idle_in_transaction_session_timeout` to 0 as it opens, so no idle timeout of the server, the login or the database ends it, however long the binary leaves it idle.
The server lets the lock go once that session ends: when the binary's `Run` closes it, or when the binary is killed and the server reads its closed socket.
When a binary opens its admin pool, it sweeps on a connection of its own (`storetest sweep <pid>`): it drops each `dispatch_test_run_…` and `dispatch_template_run_…` database of its login whose run's lock it takes without waiting, holds that lock through each drop of the run, and then lets it go (`sweepOrphans`).
The lock is the server's, so the sweep reads it whatever machine, container or temporary directory each binary runs in, as each sandboxed test action of a Bazel run has a `TMPDIR` of its own.
It drops plainly, never with force, so a database a session still uses stays for a later sweep: a process that a killed binary started, and that still uses one of its databases, keeps that database.
A process that a binary started and that holds no session on a database keeps nothing once the binary has ended.
A server restart, or a lost network, ends the owner session of a binary that still runs, and a later sweep may then drop its databases; it ends every other session of that binary too, whose run fails either way.
It writes to stderr a line for each database it drops (`storetest: swept <name>, of run <run>, …`), for each it keeps because a session still uses it, and for each drop that fails, and one more as it ends (`storetest: the sweep of the databases that ended runs left ended (…): <n> dropped, <n> kept, <n> failed`).
None of it changes the binary's exit code, since the databases are other binaries', and nothing waits for the sweep: where it has not ended once `Run`'s wait for the drops is over, `Run` writes a line that says so, and what it did not reach is the next sweep's.
Drop a database that no sweep can drop, such as one of a login no binary runs as any longer, by hand when no run is going: `drop database <name>`.
Single-segment `dispatch_template_<16 hex>` and `dispatch_test_<16 hex>` databases that a test creates directly, as `internal/dispatch/store`'s own tests do, are outside that sweep;
drop any that a killed run left by hand when no run is going.

`OpenFrom`, `Filled` and `Built` templates belong to the test binary, not the server.
`storetest.Run` drops them when the run ends.
The store package's templates of earlier versions belong to its binary too (above).
A package whose tests each need the same rows names a `storetest.Filled`, a key and a `Fill`: its template is a file copy of Open's, or of another `Filled`'s where its `From` names one.
`Fill` writes the rows once before the template is closed to connections, and each test that calls `OpenFilled` gets a clone of it, statistics included.
Under `storetest.Main`, the first test that asks for a template of the binary's own makes it.
A package whose `TestMain` is `storetest.MainEager(m, filled...)` (or `storetest.RunEager` around another harness's Main) makes each `Filled` template it names in `TestMain`, after Open's, and writes one line to stderr for each (`storetest: template "<key>" made in <d>`).
The time moves from that test to `TestMain` and is not saved: it stays in the package's time, so a run of one test by name in such a package pays for those templates even where that test opens no database.
`cmd/dispatch`'s `TestMain` makes only the `Filled` templates whose tests the whole `-test.run` and `-test.skip` patterns select (`selectedTemplates`), so a target that selects its tests by name pays for no corpus that another target's tests open.
The choice goes by the test's name alone: a run by hand without `testhooks` makes the template of a test that only a build with that tag holds.
A shard of `dispatch_test` names only the tests that it skips, so each shard makes the template of every other test, whichever shard runs it.
A `Filled` template that cannot be made fails each test that asks for it, with the error, as under `Main`.
`storetest.RunBesideFrom` makes a second list of `Filled` templates beside the package's parallel tests instead: none starts until a test first asks for one of them, so no serial test runs beside them, and then all of them start.
Each test that asks for one of them must call `t.Parallel` first.
A test that asks for one before it is made waits in `slotwait.ForSlot`, so the case cap charges the wait to no case; the clone and the rest of the test stay its own.
Each of them must be made within `storetest.BesideTemplateLimit` (2 minutes) of its start, and before the binary's waits give up.
One that could not be made, or was not made in time, fails each test that asks for it with its key and its time, and the binary exits 1 with the same line, though every test passed.
The search tests' `TestMain` makes the templates of the hidden rows and of the search results this way (`besideTemplates` in `eager_templates_test.go`).
A package whose tests clone a state a process writes names a `storetest.Built`, a key and a `Build`, which `OpenBuilt` clones.
A `Built` copies its `From`'s template, or Open's where `From` is nil, or `template1`, an empty database, where `From` is `storetest.Template1`: a `Build` that brings a database from empty to an earlier release's schema starts there.
Two `Built` templates that share one `From` copy one template of it, made once.
`cmd/dispatch` opens a `Built` that a Dispatch process builds through `dispatchSlots.openBuilt`, because that process takes one of the binary's process slots.
In `dispatch_twobuild_previous_test`, `dispatch_twobuild_previous_documents_test`, `dispatch_twobuild_same_test` and `dispatch_twobuild_same_documents_test` (`DISPATCH_TEST_TEMPLATES_FIRST=1`), `TestMain` first runs each test of the shard up to the first Dispatch process of its own (`makeTemplatesFirst`), and that makes each template that the test opens before it.
So the process that builds a template waits for no slot that a test holds, and no test's own time, which the case cap bounds, includes the making of a template.
The making still takes its time from the shard's deadline.
A test that opens a template after its first process makes that template in its own time, so open each template first.
A test that fails or stops in that first run changes no result, because it runs again after it, and a template that could not be made fails each test that asks for it.
The first run's output is `templates-before-the-tests.log` in the shard's undeclared outputs.
With `-test.failfast` there is no first run, because Go counts a failure of that run in the run of the tests too.

Each database `storetest` hands out, and each store a test opens with `store.Open` and no option, builds each marked build of a table at or below `store.LargeTableBytes` in the step with no budget.
Only the opens of `envoy-dispatch migrate` and of an operator's command give the step its budget (`store.WithIndexBuildBudget`), so a test under CI's load never finds a small index owed, and an open that a test adds needs no option.
The size split applies to every open: a test's tables stay at or below the bound, unless the test gives a lower one (`store.WithLargeTableBytes`, in a build with `testhooks`, or `DISPATCH_TEST_LARGE_TABLE_BYTES` for a Dispatch process it starts), and then its marked builds of larger tables are recorded as owed.

`DISPATCH_TEST_WITHOUT_OWABLE_INDEXES=1` gives a test a database as a deployment's is while the background job still owes the indexes of the marked builds (`store.Store.OwableIndexes`), so the server's reads of their tables, and the migrations after them, run without those indexes.
Only a test binary built with `-tags testhooks` honours it, as every Bazel target of the module is; one built without the tag ends at its start when the variable is set.
Under it each template `storetest` builds drops each of those indexes once it is built: Open's after its search indexes and retirements, the store package's newest (`storetest.ServerTemplate`) after its search indexes, and each `OpenFrom`, `Filled` and `Built` template after its migrate, `Fill` or `Build`.
Where such an index replaces a retired one (`store.RetiredIndexes`), the retired one is built again first, since a deployment's stands until its replacement is built.
Each writes one line to stderr, `storetest: dropped <n> of the <m> owable indexes from <name>`.
The name of each such template of Open's and of the store package's newest version ends in `_no_owable`, so it never stands in for one that holds the indexes, and neither kind's sweep drops the other.
Each database `Open`, `OpenFrom`, `OpenFilled` and `OpenBuilt` hand out is read once opened, and its test fails, naming the index, where an owable index stands on it; `storetest.DropOwableIndexes` drops them again after a test applies more migrations.
The store package's templates of earlier versions drop them too, with the same line under `store test:`, and the copies `openMigratedTestStore` and `openTestStoreWithPool` hand out are read the same way.
`cmd/dispatch`'s tests start each Dispatch process whose binary lists `DISPATCH_TEST_INDEX_BUILD_JOB_OFF` with that setting at `1` under the variable, so no process builds the dropped indexes again.

In a test built with `testhooks`, each store that `storetest` makes gives four bounds of the migration runner an end of its own in place of their durations (`pgmigrate.Locking.Deadline`, set through `store.Store.SetLockingDeadlineForTest`); the store of a template's build gets it with `store.WithLocking`, in a test built without `testhooks` too.
These bounds are the one second of the lock watch's cutting reading, the reading that cancels a wait at the run's budget cut (pgmigrate's `deadlineCancelTimeout`, read on the wall clock whatever the runner's clock), the one second in which a concurrent build or drop that failed, or a search index build, gives its session's settings back (pgmigrate's `diagnosisCleanupTimeout`), the five seconds of the reads of a lock holder's diagnosis (`pgmigrate.LockTimeout`), and the one second of that diagnosis's rollback and close (`diagnosisCleanupTimeout`).
The same end also bounds the restore after a migration's build or drop that succeeded, which a store of a deployment runs with no bound.
A store that a test gets ends them at the moment that test's waits give up (`testwait.GiveUpAt`).
A store of a template's build has no test, so it ends them at the moment a wait in `TestMain` gives up (`testwait.MainGiveUpAt`), no later than any test's: the `-timeout` flag's deadline, counted from the process's start, less testwait's margin.
The build of `Open`'s template ends them `testwait.CleanupShare` later, inside that margin (`templateLocking`): its lock waits last until the give-up, and the diagnosis of the holder comes after the wait.
Such a build that `TestMain` makes runs before testing arms its alarm, so a restore in it that never answers ends at that bound, rather than holding the binary until cmd/go's kill, and the build fails with an error that names the migration; each test that asks for that template then fails naming its key.
Under `-timeout 0`, where the binary has no deadline, a store that `storetest` opens for a test arms none of the four, and the store of a template's build keeps a deployment's four: `testwait.MainGiveUpAt` then reports no end, and nothing that takes the binary's give-up turns it into an unbounded `Deadline`.
A loaded server only slows those statements, so a test that checks a schema or a recorded identity fails on what its migration did, not on how long the server took to answer the restore.
Setting this Deadline changes no other bound or timer of a store returned to a test: the lock watch still ticks, the pause between two attempts and the pause between two tries of the migration key stay real, and the retry budget spends real time.
Each store gets a deadline of its own, so setting it changes no other store, those of a test beside it included, and a test that takes such a store still runs beside the others.
A store that another package's test opens itself, such as a store on the URL that `Empty` or `CopyOf` answers or a `&store.Store{Pool: …}` it builds, takes that test's give-up through `storetest.WithTestDeadline`, and keeps a deployment's bounds where the test has no deadline.
A store that another package's `OpenFrom` migrate or `Build` opens takes the binary's through `storetest.WithBuildDeadline`.
Code under test that opens a store of its own, as a command's `run` does, takes the binary's give-up where the package's `TestMain` calls `pgmigrate.DefaultDeadlineForTest(testwait.MainGiveUpAt())`, which fills each zero `Deadline` in that process; a binary with no deadline, such as a test binary run as a server, keeps a deployment's bounds.
In a build with the `testhooks` tag, `pgmigrate`'s, `internal/dispatch/store`'s and `internal/cipher/store`'s `TestMain` call `pgmigrate.PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt())` instead, the two stores' through `pgmigratetest.PanicOnZeroDeadlineCuts`, so a watch armed to cut with a zero `Deadline` panics there wherever the binary has a deadline; one binary cannot call both.

Open's template migrations, search-index builds and index retirement run on one store, which `store.WithLocking` opens under the clock and bounds of `templateLocking`.
Its transactional and concurrent-index lock waits, including a leftover's concurrent drop, take its lock_timeout to `MainGiveUpAt`; transactional statements and standalone drops take statement_timeout to `CleanupShare` after it unless a migration explicitly declares its own bound.
Concurrent builds still disable statement_timeout and transaction_timeout through pgmigrate's existing build path.
The store's Deadline is `CleanupShare` after `MainGiveUpAt`, so the error of a wait that lasted until the give-up still names its holder's query and locks, and the post-build restore ends there too.
The search-index watch takes its pooled connection on that clock and lock timeout too.
The advisory unlock's error is part of the build's result, so its `LeaseCallOn` uses that clock too, not a five-second wall-clock bound.
The partition step (`partitionTemplate`) runs on the build's own store, in a context that ends at `MainGiveUpAt` on that clock: `store.EnsureTextTreePartition` takes no clock, and gives each lock wait its own 500 ms.
Deployments keep the real clock and the five-minute `IndexBuildLockTimeout`, which the template's search-index test reads back as 300000 ms on the original store.
PostgreSQL judges lock_timeout on its own clock: moving a Go fake clock proves the watch's pool-wait bound, not a five-minute SQL lock wait.
The permanent holder test uses a short real give-up; a longer real-wait proof can overlay its give-up without changing production's bound.

`cmd/dispatch`'s supertag-node tests share one validated disk migration set per binary (`loadStoreMigrations`, `supertag_nodes_test.go`).
Callers must treat the migrations and their `Replaces` slices as read-only.
The cache stores no database state, so tests still execute backfills and upgrades on their own database copies.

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
`testpool` is a public package of the Envoy module, which the daemon imports through its replace, and imports only pgx and the standard library.

A test that needs an Envoy binary takes it from `packages/daemon/internal/testbuild`'s `EnvoyBinary`.
Configured Bazel tests use declared binary runfiles.
Plain Go tests use a named prebuilt directory when supplied, or build each command once per test process;
`testbuild.Main` removes the build directory when the run ends.

A test that needs the Envoy listener production runs, rather than the checkout's, takes `packages/daemon/internal/testenvoy`'s `Start` with the binary `testenvoy.PinnedBinary` answers:
the listener `scripts/e2e/lib/live-rig.sh` builds from the commit `pinned.go` names.
`PinnedBinary` refuses a binary whose Go build information names another commit or a modified tree, and skips the test where the script named none.
The package's own tests run the checkout's listener (`testbuild.EnvoyBinary(t, "./cmd/listener")`), since they hold the helper and not a release.
`scripts/e2e/docs/lib/live-rig.md` says how a live proof runs on the rig that starts it, `startRig` in `packages/daemon/internal/daemon/rig_live_test.go`.

A test changes no server setting (`fsync`, `full_page_writes`, `max_wal_size`): the server
`DISPATCH_TEST_DATABASE_URL` names can hold other databases, such as the local Dispatch's on
`packages/envoy/scripts/dev-postgres.sh`'s container.
