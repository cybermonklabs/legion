# Database migrations

Boot applies `internal/dispatch/store/migrations/*.up.sql` in version order and records each version in `schema_migrations`, which it creates under the runner's advisory lock, so processes booting together against an empty database migrate one after the other.
Version 8 is an empty file: that version was recorded from Go by the one-time conversion of pre-Proof `Y.Text` rooms and offset anchors into Proof trees and mark anchors, which every deployed database has already run.

**A migration must leave the release before it able to read and write the schema.**
A rolling update runs the old build and the new build against one database at once (Running more than one process, above), and the old build applies no compatibility shim:
nothing at boot refuses a schema newer than the binary knows, since the runner applies the versions it has not recorded and judges only the versions it has a file of (`internal/dispatch/store/store.go`, `migrate`).
A later release records the identity of each version's first file (`pgmigrate.Migration.RecordedIdentity`, "A recorded version under another file" below), so what it records of a version the old build has a file of is an identity that file accepts.
So a schema change is expand-then-contract across two releases.
The expanding migration adds, with a default or a backfill, and the release that ships it writes both shapes;
the contracting migration — one that drops, renames or narrows — ships no earlier than the next release, once no running build reads the old shape:

- A `not null` column is added with a default
  — a constant default rewrites no row — and the release that ships it writes the column on every insert;
  the release after it may drop the default, once no build inserts a row without the column.

- A rename is two migrations in two releases:
  the new column added and filled (a backfill for the rows already stored), its release writing both columns, then the old column dropped a release later.
  One `alter table … rename column` breaks every statement the earlier release still sends.

- A narrowing — a type made smaller, a nullable column made `not null`, a check added
  — ships behind a release that writes only the values the narrower shape admits, and narrows in the release after it.

No migration is an exception to that rule: a change that cannot be written that way is split into releases that can, so no release stops every server process.
`0113`, `0117` and `20261111210103` below were each deployed with no server of the earlier release running, under an exception this rule no longer has (`20261111210103` ships in `legion-envoy-v30.11.0`), and a deployment still on a release before one of them crosses it once that way, before it runs more than one replica.
So a release from a build below `20261111210103` onto this one or any later one is stop-the-world: stop every server process of the old release, then start the new one.
The two-build guarantee does not cover that release, and it is an outage for as long as the migration and the new release's start take; it covers every release after it.
The pre-deploy census ("Pre-deploy census" below) is unchanged by that rule and still applies to every migration:
it is taken before any migration of the release applies, and a census that refuses fails the deploy before the service moves.
The rule in brief is `internal/dispatch/store/README.md`, beside the migrations directory rather than in it, since the loader below refuses a set holding a file named anything else.

**A column that holds a credential, or a hash of one, is on the list of columns that the deployment's read-only database login does not read before the release that adds it reaches that deployment's production.**
A migration that adds such a column names it, in its pull request, to whoever keeps that list, so that it is on the list by then.
That login reads each table a later migration adds from the moment the table exists, so a column that is not on the list is readable through it from the first deploy of the release that adds it.

A migration added from now on is named `<UTC timestamp>_<name>.up.sql`, the timestamp the moment its author created it, `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`), with its census as `<same timestamp>_<name>.census.sql`.
The numbered versions are the sequence the set grew up with;
every one of those files keeps the number it landed with, and no number is added again:
the series closed at `0161_delivery_run_warnings.up.sql`, which `migrationid` records once for Dispatch, and a set holding a number above it is refused (`migrationid.Check`), so a branch that takes the next number fails on its own, before it merges.
Two pull requests open at once used to take one number each and collide only when the first merged
— nothing conflicts in git — while two timestamps taken a moment apart belong to their own authors.
The version is the file name's leading digits read as a number, as before, so every timestamp orders after every number and timestamps order among themselves by time.
A 14-digit version is past what an `integer` column holds, so `schema_migrations.version` is a `bigint`.
A database created before the change keeps its `integer` column until a boot whose set holds a timestamped migration, which widens it once, in the same locked transaction that creates the table (`prepareVersionTable`):
a boot with no timestamped migration leaves it alone, because the release before this change reads `max(version)` uncast and would fail that read once on every connection that prepared it while it still serves.
So this release is rolled out before any release that carries a timestamped migration:
a deployment that skips it costs the release it replaces one failed `/healthz` schema read on each connection that prepared the uncast read, which pgx then drops.
`schema_version` in `/healthz` is still `max(version)`, the highest version applied
— which is not proof that every version below it is applied, since a migration can merge below one a database already has.
The auto-deployer's rollback guard compares the whole set of recorded versions for that reason, rather than `max(version)` (`packages/envoy/deploy/README.md`, "Auto-deployer").

A migration that merges below one a database has already applied still runs there, exactly once, at the next boot:
the runner applies every version `schema_migrations` does not record, not only those above the highest it does, normally in its own transaction with its version row (`TestMigrateAppliesAMigrationThatArrivedBelowOneAlreadyApplied` and the proofs beside it in `internal/dispatch/store/migrate_out_of_order_test.go`).
Within one boot the runner applies the versions the database lacks in version order, so a fresh database applies the whole set in that order;
but a deployed database applies a migration when the release carrying it deploys.
If T2 deploys before T1 merges, that database applies T2 then T1 while a fresh one applies T1 then T2.
So a migration must not depend on its order relative to one written in a concurrent pull request, another branch open at the same time;
one that needs another's effect is written after that one has merged.

The runner applies every version it has not recorded, so before it touches the database it reads the whole directory the binary embeds (`pgmigrate.LoadBuilt`, every check `pgmigrate.Load` makes but the parse of non-transactional migrations below) and refuses to start, applying nothing and naming every file concerned, when two migrations share a version (it would apply the first and skip the rest as already applied;
keep the version on the file that merged to `main` first, since a database may already have applied it, and give each of the rest the UTC moment it was created), when a file is named other than `<version>_<name>.up.sql`, `<version>_<name>.down.sql` or `<version>_<name>.census.sql` (a `.down.sql` is a rollback script an operator runs by hand, and a `.census.sql` is the migration's census, "Pre-deploy census" below;
each needs its `.up.sql`), when a census is not one `select` or calls a function it may not (below), when a version is not decimal digits of a positive number the `bigint` column holds, and when a file cannot be read.
The directory is embedded with `all:`, which keeps a name beginning with `_` or `.`, so such a name is refused like any other.
An editor's swap file therefore stops a locally built `envoy-dispatch` from booting, and fails the store's tests, until it is removed, and a binary built while it was there keeps refusing to boot until it is rebuilt;
Vim writes its swap file beside the file it edits by default.
What no directive embeds, such as a symlink, a `.git` or a hidden name Go's module paths refuse, never reaches the runner, so only the store's tests catch it (`pgmigrate/pgmigratetest.CheckEmbedsEveryFile` names each cause).
Versions are applied by their number, not by file name, and the store's tests require every file on disk to be embedded (`TestEveryMigrationFileIsEmbedded`) and the identifiers to be the numbered migrations 1 to the number the series closed at (recorded once in `migrationid`), each taken once with none above it, and a real UTC instant above them (`TestMigrationSetTakesNumbersThenTimestamps`, `migrationid.Check`), both reading file names alone.

**A recorded version under another file.**
`schema_migrations` records three facts of each applied migration beside its version.
`name` and `checksum` hold an identity: a file's name, without its directory, and the sha256 of its whole text, in lower-case hex.
For a file with no `-- replaces:` line that identity is the file's own; for one with them it is the one its first line names, the version's first file (`pgmigrate.Migration.RecordedIdentity`), so every release whose file of the version is in the chain accepts it.
`applied_checksum` holds the sha256 of the text the runner applied, so a database that ran an edit of the file this build does not hold, such as another branch's, is told apart from one that ran this build's text.
A row the runner fills, which an earlier runner wrote, records no applied text, since nothing says which text ran.
The runner adds the nullable columns itself to a table an earlier runner made, in the locked transaction that creates the table (`prepareVersionTable`), reading the columns first so that the `alter table` runs once per database:
it takes `ACCESS EXCLUSIVE` on `schema_migrations`, and its wait is bounded by [`pgmigrate.LockTimeout`](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
A wait that outlasts it, behind a `pg_dump` or a census, rolls the transaction back and tries it again, up to `pgmigrate.LockTimeoutAttempts` times with a pause between, as a migration is tried (`pgmigrate.RetryVersionTableLockTimeouts`); a holder that outlives every attempt fails the boot with the lock-timeout error, not a refusal.
Adding the columns is a catalog change that rewrites no row; where the same boot also widens the version column (above), once, for a table from before the timestamps, the one statement does both, and the widen rewrites the table's few hundred rows.
Every statement the release before it sends on the table names its columns, so that release serves beside it while it rolls, and the rows it writes record no name.
In the same transaction, before it applies anything, the runner reads every row and judges it against this build's file of the row's version (`pgmigrate.Reconcile`):

- A row whose name is null, which is every row a runner before this one wrote, and one written by hand, is filled with the recorded identity and never refused; a name that is not null, the empty string included, is judged like any other.
  Each fill logs `pgmigrate: recorded the identity of a migration applied before the runners recorded identities` at INFO, with the table, the version, the name and the checksum.

- A row whose identity is neither the file's own nor one its replaces lines name is refused.

- A row whose identity passes, but whose applied text is neither the file's own text nor one its replaces lines name, is refused: the database ran an edit of the file this build does not hold.

- Any other row passes and is left as it is: the release that recorded it still finds what it records there and boots, as a rolling update and the auto-deployer's version-only rollback need, on a database an earlier release created and a later one migrated forward (`TestTheReleaseBeforeBootsOverADatabaseTheNextReleaseBootedWithAReplacedFile`).
  A second edit of the same file keeps the first replaces line first and adds one naming the first edit's identity after it, so the chain covers every text a database may have applied, and the recorded identity stays the version's first.

- A version no file of the build has is left as it is, as before: an image rolled back meets the versions a later one recorded.

The refusal names the version, what the database records and what the build's file is, and both ways out:

```text
migrations refused, none applied: version 20261117022936 is recorded as 20261117022936_legion_current.up.sql sha256:<recorded>, and this build's file of version 20261117022936 is 20261117022936_legion_current.up.sql sha256:<file>: if this database ran another branch's or an earlier commit's migration, or an edited schema migration, reset it (drop it, create it empty and let the server migrate it); if the edit is intended (a replaces line accepts this database as it is, so it is safe only when the edit changes no schema (a comment, say); a database that ran an edited schema migration is reset instead), add this line to 20261117022936_legion_current.up.sql, after the replaces lines it has (its first replaces line names the identity version 20261117022936 first shipped with): -- replaces: 20261117022936_legion_current.up.sql sha256:<recorded>
```

A file whose replaces lines name other identities adds `, whose replaces lines name only <identity>` after its own.
A refusal of the applied text reads `version <v> is recorded as <identity>, which this build's file of version <v>, <file>, accepts, but the text applied under it has sha256 <text>, which neither that file nor its replaces lines name`, and offers the lines that would accept that text.
The runner gives the key back between that judgment and each migration, so another process can record any version in between: before it applies a migration, the runner judges every row again against its whole set, and applies nothing while any row is refused, in either apply mode.
Such a refusal reads `apply migration <version>: check migration: version …`, and the migrations the boot applied before it stay applied.
A lock timeout, or a failed read or write of the table, reads `read or record what schema_migrations records, none applied: …` instead, and asks for no reset.
The runner takes that step only for a migration the judgment above did not read as recorded.
A version that judgment read, in the transaction that judged every row of the table against the whole set, is applied, so the runner takes no locked transaction or connection of its own for it, where before it took one for every migration of the set: a boot of a migrated database now takes the prepare's transaction alone, and a deployment's boot takes it plus the migrations the release brings.
A migration the judgment did not read as recorded still goes through the whole path above, so a version another process records in between is still found there (`TestABootJudgesOnlyTheMigrationsItsPrepareDidNotReadAsRecorded` counts the judgments, and `TestMigrateAppliesNothingWhileAnotherBootRecordsAConflictingVersion` holds the refusal).
What the operator does:

- A database that ran another branch's or an earlier commit's migration, or an edit of one, such as a development database or a preview stack's, holds a schema this build never wrote: reset it, by dropping the database, creating it empty, and starting the server, which migrates it from the first file.
  This includes a fresh preview or development database that a newer build created and an older build then boots: the older build refuses it, and you reset it.
  It includes too a development or preview database whose rows recorded no name when a branch's build first booted it under this runner, where that branch edits a migration in place and its file does not yet declare main's identity of it in a replaces line: the boot filled the row with the branch's own identity, not main's, and main refuses that identity, so you reset it.
  A branch whose edited file already declares main's identity, as the pre-merge check requires, fills the row with main's identity, and main boots on it.
  A production database meets this refusal only on a rollback by hand to a release it never ran, one older than the release that first applied a migration it holds; roll back only to a release the database ran, as the auto-deployer does, which rolls back to the image that was running, and only when the deploy applied no version.

- A file renamed, or edited on purpose in a way that changes no schema (a comment, say), whose schema the database already holds, takes the line the refusal names, alone on a line of its own and outside every literal; in a `-- pgmigrate:non-transactional` file it goes after the marker, which stays the first line, and the loader refuses a file whose marker stands on any other line, naming it, since such a file would run in a transaction.
  A replaces line accepts the database as it is, so an edit that changes the schema takes none: a database that ran the earlier text would lack the edit's tables or columns, and is reset as above.
  The first replaces line names the identity the version first shipped with, and a later line goes after the ones there, in their order; the next boot accepts the row as it is.
  The line names a `<version>_<name>.up.sql` of the file's own version and 64 lower-case hex digits, and the loader refuses the whole set, naming the file and line, for a line that begins `-- replaces:` and is written any other way, and for one that Postgres reads as part of a string literal, a dollar-quoted body or a continued string, where it would declare nothing.
  A line ending in a carriage return, as a file with CRLF line endings has, is read without it.
  Before the merge, the `envoy-go-build` job compares every migration the base already holds with the head's file of the same version, building `./internal/pgmigrate/cmd/edited-migrations` and running it with `--base <commit>` (built and run, it exits 2 when the check could not be taken; `go run` reports every failure as exit 1).
  The base is the first parent of the commit the run tests, on a pull request and in the merge queue; on the bypass check's run at main's tip (`main-bypass-check.yaml`, whose push can carry several commits) it is the commit main pointed at before that push, passed as ci.yaml's `migration-base` input, and a dispatch on main that names none fails the check.
  On a dispatch of another branch that names none, the base is the branch's merge base with main (`.github/scripts/edited-migrations-base.sh` picks the base for each run).
  It fails a head file whose first replaces line is not the base's first identity, a head file whose replaces lines do not begin with the base's, in the base's order, then one naming the base's file itself, name and checksum, since each of those is an identity or a text a database the base accepts may record, and a base file whose version the head no longer has a file of, each naming the lines to begin with, so the pull request that edits an applied migration, a comment included, meets the refusal before any database does.
  A revert of an edit is refused there too, since a database the edited release created applied the edit's text: the revert keeps the replaces lines.

**The limit.**
A release cannot accept a text it has never seen, so it refuses a database whose migration a later release applied from an edited text: a database that a later release created from empty when that release had edited a migration, and a production database that skipped the release which first shipped a migration, rolled back by hand to that release.
A release boots on a database a later release filled, since a fill records the version's first identity and no applied text.
That is the same row a development database leaves when it ran another branch's edit, and refusing it is what this check is for.
A production database is created once and booted by every later release, so a rollback onto it to a release it ran, and a rolling update over it, still boot: a later release applies no version the earlier one holds, and leaves each row's applied text as it was.
A fill records the file of the build that boots, not the text the database ran, so an edited text a database ran before the runners recorded identities is not detected: the first boot of this runner records its own file's identity for that version, and refuses nothing.
The two-build tests build their database the same way, in production's order: the previous release migrates it from empty, then this tree migrates it forward, and the previous release boots on that (`laneDatabase`, `cmd/dispatch/twobuild_harness_test.go`); the browser step starts the previous release first for the same reason (`packages/dispatch/e2e/harness-listeners.ts`).
So a pull request that edits a migration the previous release holds, with its replaces line, keeps that lane green, as it keeps production booting (`TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration`, whose control is a database the pull request's tree migrated from empty, which the previous release refuses).

Every row a runner before this one wrote has a null name, so a database's first boot of this runner fills each one with the identity this runner records of its file, and refuses none.
A migration edited in place after this runner's first release needs its replaces line, which the pre-merge check requires.
`DATABASE_URL=<url> envoy-dispatch versions`, run as a one-off task of the image about to roll out, reads in a read-only transaction what that image's next boot would do with each row, and exits 1 when a recorded version has no file, a row would be refused, or the table records nothing on the connection's `search_path`, which it reports as `NOTHING CHECKED` rather than as a clean check (`pgmigrate.CheckVersions`); a `search_path` that names no schema is an error, exit 2.
`envoy-broker versions` is the broker's, signing in as a broker pod does (`docs/site/src/content/docs/broker/operate.md`).
The pre-deploy census (`envoy-dispatch census`) reads only which versions are recorded, and judges no identity.

A file whose first line is exactly `-- pgmigrate:non-transactional` runs outside a transaction (`pgmigrate.ExecNonTransactional`).
The store's test `TestTheEmbeddedMigrationsPassEveryCheckLoadMakes` holds the embedded set to `pgmigrate.Load`, which accepts that marker only on one non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS` statement, parsed as PostgreSQL parses it; UNIQUE indexes, multiple statements and other commands refuse the whole set there.
A start does not repeat that parse, which compiles libpg_query's WebAssembly, for a set that cannot change after the build: a marked migration the database has not applied is parsed when its turn comes, and refused before its statement runs (`pgmigrate.ExecNonTransactional`), after the pending migrations before it have been applied.
The loader, at a start as in that test, refuses, naming the line, a file that holds the marker as a comment of its own on any other line, as one does with a replaces line written above it: that file would run in a transaction, and its concurrent index would fail on a fresh database.
The runner owns and closes that connection and holds the session-level advisory lock on the same migration key through the build and its separate version insert, excluding transactional runners and schema-version readers too.
Every runner takes that key by polling `pg_try_advisory_lock` as statements of its own, with nothing open between two tries, and never by a blocking call: a backend blocked on a lock keeps the snapshot its statement took, and a concurrent index build waits for every older snapshot, so a blocking wait and the build that holds the key deadlock (SQLSTATE 40P01, measured on PostgreSQL 18.6).
That holds at each of the three places a boot waits for the key (`prepareVersionTable`, `applyMigrationOnce`, `applyNonTransactionalMigration`) and at the auto-deployer's schema read.
If recording the version fails after a successful build, the next boot safely repeats the idempotent statement.
An INVALID index of the migration's own index name, on the table the migration builds on, is the runner's own leftover, from a build its lock bound cancelled or a boot that was killed mid-build: the runner drops it with `drop index concurrently if exists`, logged at WARN, and builds the index again, so one failed build no longer stops every later boot.
An index of that name on another table, valid or INVALID, is refused with a schema-qualified `DROP INDEX CONCURRENTLY` recovery command, because `IF NOT EXISTS` skips on any relation of that name in the schema and the index would never be built on the target table.
A relation of that name that is no index at all is refused by name, with its relkind, to be renamed or removed: `DROP INDEX` on a table fails, so the runner does not offer it.
An index of another name, INVALID or not, is neither dropped nor refused.
The broker's all-in-one-transaction runner refuses a marked file before applying any migration.

Every transactional migration's lock waits are bounded by the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`), set transaction-local in `pgmigrate.Exec` after the runner's advisory lock.
A non-transactional migration's concurrent build, and the drop of its leftover (below), wait up to five minutes for each lock (`pgmigrate.IndexBuildLockTimeout`), set session-local in `pgmigrate.ExecNonTransactional` after the runner's advisory lock and restored on return.
Before a transactional migration's own statements, `pgmigrate.Exec` takes a first lock, `SHARE UPDATE EXCLUSIVE`, on each table whose autovacuum can hold up the migration's statements: each table that a statement other than an insert, an update or a delete names (`alter table`, `create index`, `create trigger`, `drop trigger`, `drop table`, `truncate`, `lock table`, a foreign key's `references`), the table of each index a `drop index` drops or an `alter index` alters, and each table that a foreign key of a dropped table references, which `drop table` locks `ACCESS EXCLUSIVE` as it drops the key.
It takes them one by one in sorted order, partitions included, under a `lock_timeout` of two seconds (`pgmigrate.FirstLockTimeout`), then sets `lock_timeout` back to the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) before the migration's statements run.
It skips a table the migration creates, and a table on which the runner's login holds none of `UPDATE`, `DELETE` or `TRUNCATE`, which that lock needs; a runner that owns its tables never meets one.
It also takes none on a table whose foreign key references a table that a `truncate … cascade` empties or a `drop table … cascade` drops, though Postgres locks that table `ACCESS EXCLUSIVE` too.
An `alter index` locks its index alone, and `alter index … set (fastupdate = …)` locks it `ACCESS EXCLUSIVE`, which waits for the `ROW EXCLUSIVE` a vacuum of the table holds on each of the table's indexes, so the runner first-locks the table for every form of `alter index`; on a form no vacuum blocks, that costs what any first lock costs (below).
Two seconds is longer than `deadlock_timeout` (1 s), so Postgres cancels a routine autovacuum that holds one of those tables, even where the migration's own statements wait 500 ms.
`SHARE UPDATE EXCLUSIVE` conflicts with an autovacuum, `VACUUM`, `ANALYZE`, `CREATE INDEX`, `CREATE INDEX CONCURRENTLY`, some `ALTER TABLE` forms and another migration, and with no plain read or write (`ACCESS SHARE`, `ROW SHARE`, `ROW EXCLUSIVE`): a read or a write never waits for the first lock and can never be in a deadlock with it.
Once the runner holds it, no autovacuum holds up the migration's own statements on those tables: a routine autovacuum skips a table whose lock it cannot take at once (`VACOPT_SKIP_LOCKED`), and an anti-wraparound one, which waits for that lock instead, waits behind the first lock, and Postgres queues the runner's stronger lock on the table ahead of a waiter whose request conflicts with a lock the runner holds.
The cost: while the migration runs, the first lock holds up Dispatch's own `ANALYZE` (`internal/dispatch/graphcensus/backfill.go`), a manual `VACUUM` or `ANALYZE`, and another session's DDL or index build on those tables.
Postgres cancels none of those holders, and no anti-wraparound autovacuum, so the first lock times out on one that outlasts its two seconds, as any wait does, and the census refuses the migration while an anti-wraparound autovacuum runs ("Pre-deploy census" below); what that wait costs a boot is below.
Non-transactional migrations (`pgmigrate.ExecNonTransactional`, `create index concurrently`) take no first lock, because a concurrent index build cannot run inside a transaction that holds one.
A concurrent build waits, as a `ShareLock` on a `virtualxid`, for every transaction in its database whose snapshot is older than its own, and a `DROP INDEX CONCURRENTLY` of its leftover waits the same way for every transaction that holds any lock on its table.
Serving pods run search statements of up to 15 s all the time (`searchStatementBound` in `internal/dispatch/api/search.go`), so under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) every attempt of a build beside them gave up, and on 2026-11-29 a booting pod restarted on `20261120140004_events_message_state` for that reason.
Five minutes is above the longest statement production records, 165.2 s (`max_exec_time` in `pg_stat_statements`, read on 2026-11-29).
It does not bound a transaction: one that runs several statements, or one of the server's loops whose transactions no `statement_timeout` bounds, can outlast it, and the build then gives up as it did under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
The longer wait blocks no read or write: while it waits, a concurrent build or drop holds only `SHARE UPDATE EXCLUSIVE` on its table, and the drop's last `ACCESS EXCLUSIVE` is on an index that no session can use any more.
Its cost is that the build holds `SHARE UPDATE EXCLUSIVE` longer, which holds up an autovacuum, an `ANALYZE`, another index build or DDL on that table.
It also delays the boot, and each wait is bounded, not the attempt: a build waits more than once (for the table's writers, then for older snapshots), and an attempt that follows a timed-out one first drops its leftover.
Three attempts that each give up on their first wait take 15 min 6 s with the pauses; waits that each run close to five minutes can pass Dispatch's startup probe of 30 minutes (180 tries 10 s apart, `infra/gcp/dispatch_kube.go`), and the kubelet then restarts the pod, as it did under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
The pre-deploy census judges a non-transactional migration's lock holders against the same five minutes ("Pre-deploy census" below).
A migration queued behind a long transaction gives up instead of holding every read and write of its table behind its request.
The runner then rolls the transaction back or closes the owned connection, holds nothing for a doubling pause starting at two seconds (`pgmigrate.LockTimeoutRetryPause`: 2 s after the first attempt, 4 s after the second, `LockTimeoutRetryPause << (n-1)`) so queued requests run, and tries again, up to three attempts (`pgmigrate.LockTimeoutAttempts`, `pgmigrate.RetryLockTimeouts`).
A build that failed, or one still running, may leave an INVALID index of the migration's own name, which the next attempt drops and builds again; each of the drop's lock waits is bounded at the build's five minutes and watched the same way, so a drop queued behind a lock is a timed-out attempt like any other.
An attempt is several lock waits, the first lock's or the drop's and the migration's or build's, so three attempts bound no total: each timeout bounds each wait, not the migration.
Each timed-out attempt is logged at WARN.
A migration that times out on every attempt fails the boot; each of its own statement lock waits lasted at most the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), and each first-lock wait at most two seconds, so it has held its table's reads and writes for no single wait longer than that.
Each wait of a concurrent build or of its drop lasted at most five minutes, and held up no read or write.
The failure names the migration, the bound that ran out (the first lock's two seconds, the index build's five minutes or the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), the lock it wanted, the sessions it was queued behind with each one's diagnosis (as the census's refusals carry it, "Pre-deploy census" below), and a `pg_stat_activity` query for the sessions holding the lock;
end the holder or let it finish and start the server again.
That query can come back empty: a prepared transaction's locks carry no pid, so the join to `pg_stat_activity` drops them (LEGION-432).
A migration that needs another bound sets its own `SET LOCAL lock_timeout`, which each attempt sets again after the first lock.
On a holder Postgres does not cancel (a manual `VACUUM`, an `ANALYZE`, another session's DDL or index build, an anti-wraparound autovacuum) of a table the runner first-locks, a boot now waits less than before the first lock.
Before the release that added the first lock, each attempt's statements waited for such a holder under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) or the migration's own bound, so the runner waited in three windows, each one lock timeout long with a pause of two seconds between them, and outwaited a holder that ended before the third window closed.
The first lock waits two seconds an attempt, in the windows 0-2 s, 4-6 s and 10-12 s after the first attempt starts, so a holder that ends after the first lock's third window, and before the third of those earlier windows of the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) would have closed, now fails the boot.
A migration's own `SET LOCAL lock_timeout` no longer lengthens its wait on these holders, because it bounds the statements after the first lock and not the first lock.
The secrets broker's runner applies every migration in one transaction, so it does not try again:
rolling one attempt back would roll back the migrations before it too.
On a holder Postgres does not cancel (above), its one attempt now waits two seconds, the first lock's, where it waited for the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).

The runner also applies each migration with `standard_conforming_strings` on, `backslash_quote` at `safe_encoding` and `client_encoding` at `UTF8` (`textSettings` in `internal/pgmigrate/lock.go`), set in the statement that sets `lock_timeout`: transaction-local in `pgmigrate.Exec`, or session-local and restored on return in `pgmigrate.ExecNonTransactional`.
So Postgres reads a migration's text as the census reads it ("Pre-deploy census" below), whatever a session setting, a connection option or a database default says.
A `set` without `local` in a migration stays on its connection after the migration's transaction ends, until the runner resets the connection's session (below).
So no later migration meets the setting.
With `standard_conforming_strings` off, a backslash before a quote in a plain literal escapes that quote, so a text that the census reads as one statement can hold a second statement for Postgres.
With `client_encoding` at `SJIS`, the last byte of a UTF-8 character and a backslash after it can be one character, so that backslash escapes nothing.
With `backslash_quote` off, Postgres refuses a `\'` in an `E'…'` literal, which the census reads as an escaped quote.
The runner needs a database whose encoding is `UTF8`: migration `20261130131125_pull_request_texts` refuses every other encoding, `SQL_ASCII` included, with the line `dispatch: database <name> has encoding <encoding>, and the attribution of a pull request needs UTF8`, and a database whose `lower()` or `upper()` folds an ASCII letter in another way than the collation `"C"` does, with a line that names the collation (`attribution_database_refusal()`).
Its census answers `1` for such a database, so the pre-deploy census stops the deploy before a pod is replaced.
With `client_encoding` at `UTF8`, Postgres converts the text of each migration to the database's encoding, and it stops at the first character that this encoding does not have.
On PostgreSQL 18.6, `select 1 -- em dash —` fails on a `LATIN1` database with `character with byte sequence 0xe2 0x80 0x94 in encoding "UTF8" has no equivalent in encoding "LATIN1"`; a `SQL_ASCII` database runs it, and the guard of `20261130131125` refuses that database all the same.

At the start of each migration the runner also gives `session_authorization`, `role` and `search_path`, in that order, the values that `reset` gives them (`resetSettings` in `internal/pgmigrate/lock.go`): transaction-local in `pgmigrate.Exec`, or session-local and restored on return in `pgmigrate.ExecNonTransactional`.
Postgres resolves a name that a migration writes without its schema by these three settings.
`search_path` lists the schemas that a lookup searches, and its default starts with `"$user"`, the schema named for the session user, which `session_authorization` sets.
`role` sets the current user, whose privileges decide which of those schemas a lookup can use.
`session_authorization` comes first, because a change of it ends a `set role` and changes the user that `role` and `"$user"` depend on.
A migration can change each of the three for the session, with a `set` or through stored code that calls `set_config`, such as a column default, a check constraint, or a domain's check or default.
The change stays on the connection after the migration's transaction ends, until the runner resets the connection's session (below), so no later migration meets it.
The runner still gives the three these values at the start of each migration, whatever session the pooled connection brings.
Without either reset, on PostgreSQL 18.6, an insert ran a column default that put another schema first in the `search_path`.
The next migration on that connection added a column of type `mood`, which then named that schema's domain `mood` in place of the enum that the census read, and Postgres rewrote the table.
The census reads with the same three values ("Pre-deploy census" below), so a migration resolves its names as the census did, whatever an earlier migration did to the session.
The value that `reset` gives comes from a connection option, the role's default or the database's default, and never from a session `set`.
So the census and the runner must connect as the same login with the same connection options, which gives both the same values.
In a deployment, both take `DATABASE_URL` from the same Secret.
The runner gives the three these values for its own check and record of a migration's version too: before the check, and again after the migration's statements (`pgmigrate.Pin`), since stored code that a migration runs can change them for the rest of its transaction.
Without the second reset, stored code that put another schema with its own `schema_migrations` first in the `search_path` made the runner record the version in that table.
The runner does not give the three these values between two statements of one migration, so stored code that one statement runs can change what the names of a later statement of the same migration resolve to.
In a migration that the census exempts, only an added column's default runs code.
The census holds that default to a constant, a cast of a constant, an SQL value function or a stable or immutable `pg_catalog` function with no argument.
So such a change reaches a later statement of an exempt migration only through a cast whose function is user-written and not volatile.
Only an earlier release can have created such a cast, because a pending `create cast` stops the census's catalog reads ("Pre-deploy census" below).

After each migration's transaction ends, the runner gives its advisory key back and then resets the connection's session, before the connection goes back to the pool (`pgmigrate.ResetSession`).
The reset runs `discard all`, which gives every setting its `reset` value, ends a `set role`, and drops the temporary tables and prepared statements that the migration left.
It then runs pgx's `DeallocateAll`, because the pool runs in cache-statement mode, and pgx would otherwise name prepared statements that the server dropped (SQLSTATE `26000`).
The reset runs after the unlock, because `discard all` also releases the session's advisory locks.
A connection whose reset fails is closed, not given back.
The non-transactional path closes its connection, so it needs no reset.
The secrets broker's runner resets its connection the same way, after the one transaction in which it applies its whole set.
Without the reset, a migration's `set statement_timeout = 0` without `local` stayed on the pooled connection for the service's next queries.

The notes below describe some of the migrations, numbered and timestamped alike; not every migration has one.
A new migration describes itself in the header comment of its own `.up.sql`, as `0129_document_edit_notices.up.sql` does, and adds nothing here, so two pull requests that each add a migration do not edit this section.

Migrations `0056`–`0062` make search indexing linear.
Each table has its own migration, so its transaction holds an `ACCESS EXCLUSIVE` lock only for the `DROP EXPRESSION` and trigger setup;
`0062` re-indexes only rows holding sixteen or more underscore-joined segments under `ROW EXCLUSIVE`.
Their censuses answer `0` for 0056–0061, which neither refuse nor rewrite a row, and, for 0062, the candidate rows whose stored vector the new expression changes.

Migration `0063_doc_settlements_pending` creates the table in which every durable document update records the settlement it owes, which the settlement deletes when it commits.
A room's load and the server's minute-by-minute resumption arm the settlement a row names, whether or not the document's issue is closed, so one that a shutdown or a close cuts short still runs.
It creates a table and touches no row; its census answers `0`.

Migrations `0064`–`0066` let an approval request follow its document's versions.
`0064` backfills `requested_version` into every approval ask from its `version`, rebuilds `asks_approval_kind_check` to require it, and adds the nullable `asks.handed_back_reply_id` and an insert trigger that gives an older binary's approval row the same value; it locks `asks` alone.
`0065` sets `comments.created_at`'s default to `clock_timestamp()`, so a comment is stamped when its insert runs, under the owner lock every comment write takes, and an ask's newest reply is the one that committed last; it locks `comments` alone.
This build's two comment inserts (`queueCommentRow`, which the comment route and an issue write's own comment take, and `replyComment`) read `clock_timestamp()` under that lock before the insert, plan their writes on it and write it explicitly, so their comments take the same order.
`0066` adds `handed_back_reply_id`'s foreign key to `comments`, which takes `SHARE ROW EXCLUSIVE` on both tables, as adding any foreign key does:
a write waits behind it, a read does not.
In one migration, the column's key held `asks` `ACCESS EXCLUSIVE` while it waited for `comments`, and a comment write that went on to read `asks` deadlocked with it.
A comment write that goes on to write `asks` (accepting a suggestion, or an edit under a comment's anchor, whose version moves the approval request) can still close a cycle with `0066` while it waits for `comments`, and under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) either side could lose it:
Postgres checks a waiter once, `deadlock_timeout` (1 s by default) after it starts to wait, so a write that closes the cycle within that second fails `0066` and one that closes it later is itself the victim, answered `500`.
`0066` therefore sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout`:
it gives up first (`55P03`, nothing applied), the write finishes, and the runner's next attempt, or the next boot, applies it;
the cost is that a comment write holding `comments` past half a second on every attempt fails that boot too, and so does an autovacuum of either table that Postgres does not cancel for the runner's first lock: an anti-wraparound one, or a routine one where `deadlock_timeout` is not shorter than the first lock's two seconds, since the first lock then gives up before Postgres cancels the autovacuum; the census refuses both (below).
Every census answers `0`: 0053's check guarantees every approval ask a `version` to backfill from, and the other two change no row.

Migration `0067_user_agent_reply_read` creates the table of replies a human has read by id, which the broadcast page writes for the replies it shows and the unread count leaves out, beside the per-session read mark, and its `(login, session_id)` index, which the read mark's prune of one session's rows reads.
It creates a table and touches no row; its census answers `0`.

Migration `0068_people` creates `people`, everyone who has signed in, holding the sign-in pool's refresh token for a person who signed in through it, and drops `users`, the GitHub OAuth token pair of each GitHub login that signed in, which the GitHub proxy acted with before it read GitHub as the App.
It locks `users` alone, `ACCESS EXCLUSIVE` for the drop; `people` is new.
Its census counts the `users` rows the drop deletes.

No migration retires the refresh tokens that `0068`'s release stored in plain text:
every boot does (Identity, above), since a task of that release can write one during the roll, or after a rollback, once every migration has run, and a token written after a boot waits for the next one.
So once the last task of the earlier release is gone, the deployer restarts Dispatch once and then checks three things:
that boot logged `failed=0`; no `a sign-in replaced a refresh token the pool did not revoke` line has appeared since the roll began (each one names a person to sign out at the pool);
and `select count(*) from people where refresh_token is not null and refresh_token not like 'v1:%'` answers `0`.
A boot line with `failed=<n>` above zero names each token it could not revoke in an ERROR line;
the next boot tries again, and signing that person out at the pool ends it at once.
A non-zero count with no such line is a token a task of the earlier release wrote after the last boot, which another restart retires.

The boot revokes only the plain-text tokens still in `people`.
Under `0068`'s release a sign-in that replaced a person's token, or a logout that cleared it, removed it without revoking it, and it stays valid at the pool until it expires in any backup that holds it.
So if any database backup was taken between `0068`'s deploy and the post-roll restart, either delete those backups or sign out at the pool everyone whose `people.signed_in_at` is after `0068`'s deploy.

Migration `0071_agent_artifacts` gives an artifact a third owner, an agent's conversation:
the nullable `artifacts.session_id`, a check that every artifact has exactly one owner (an issue, `issue_key` with its `project_key`;
a project, `project_key` alone; or a session, a non-empty `session_id` alone), and `project_key` made nullable for the session's rows.
`ref_key`, 0009's generated column, becomes a plain column that a `BEFORE INSERT OR UPDATE` trigger (`artifacts_ref_key`) fills, as `0058` did for `search`:
`DROP EXPRESSION` keeps every value and rewrites no row, the trigger computes 0009's expression for every other row and `agent/<session id>/<slug>` for a session's, and `artifacts_ref_key_key` keeps it unique.
It adds the partial index `artifacts_session_id`, which serves the two lookups an upload to an agent's conversation makes by `session_id` (its artifact by name, and whether a slug is taken).
It locks `artifacts` alone, `ACCESS EXCLUSIVE` for milliseconds while the check reads its metadata rows;
its census counts the rows the check would refuse, `project_key is null`, which 0009's `not null` keeps at `0`.

Migration `0082_answers_by_person` adds two partial indexes for `GET /api/v1/me/answers`:
one on `events` for user-authored `ask.answered` events, which the route filters to events whose actor is the answer's user, and one on `comments` for user replies on asks.
Building them takes `SHARE` on `events` and `comments`; its census answers `0` because it refuses and rewrites no row.

Migration `0087_search_vector_bound` creates `search_vector` and replaces the bodies of four search triggers' functions (documents, comments, asks and messages) so that each builds its vector with it ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
Replacing a function locks no table, and for every text whose vector fits, which is every row already stored, the new functions build the vector the old ones did, so it re-indexes nothing; its census answers `0`.

Migrations `0088_issues_title_lexemes` and `0089_issues_title_lexemes_backfill` store each issue title's lexemes, which the duplicate-title check reads ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
`0088` adds `issues.title_lexemes` with the constant default `{}`, a catalog change that rewrites no row, so it holds `issues` `ACCESS EXCLUSIVE` for milliseconds (3 ms on 2,905 issues with production's titles), creates `title_lexemes(title)`, the one definition of a title's lexemes, and has the issues trigger build `search` with `search_vector` and fill the column on every insert and every retitle.
`0089` fills it on every issue stored before, under `issues` `EXCLUSIVE` taken before it writes a row:
a read does not wait, while every write of an issue's row, and of a row that references an issue, waits until it commits (0.58 s on those issues at load 85).
The update alone locked each issue's row in the order rows lie on disk, which a reparent, locking its two issues in key order, could cross:
on 60,000 issues the two deadlocked (`40P01`) in each of two runs, and with the table lock the reparent waited for the migration and committed.
Neither refuses a row; both censuses answer `0`.

Migration `0091_artifacts_project_documents` adds the partial index `artifacts_project_documents`, on `artifacts (project_key)` where `issue_key` and `session_id` are null: a project's unlinked documents.
Settlement of a project document holding an ask block no ask of its own indexes reads its project's other documents through it, for the ask the block may be a copy of and for the copies of an ask it retracts, and so do the answer and resolve routes, for the copies of the ask they close (LEGION-651).
Building it takes `SHARE` on `artifacts`; its census answers `0` because it refuses and rewrites no row.

A decided ask that a release before LEGION-651 reworded gets back, in code, the wording its decision was given on:
the `previous` wording of the first `ask.edited` after its latest `ask.answered` or `ask.resolved`, with no `ask.opened` between.
No migration rewrites those rows, since the census refuses one that does (Pre-deploy census, below).
Every boot runs the restoration over every decided ask in one statement (`docs.Service.RestoreDecidedWordings`, bounded at 30 s), reading `events` through `events_ask_payload_id` and writing only the rows whose wording differs;
it logs `dispatch: restored a decided ask's wording` for each with the ask, its document and the question it asks again.
In the same transaction it marks owed, in one upsert, the settlement of each restored block ask's own document, whose block still asks the rewording beside the decision, and of every other document of each restored ask's owner whose latest version holds the ask's block with no ask of its own under that id, a copy that may have matched the rewording and shown the decision on it, and arms those settlements once it commits; then it logs `dispatch: restored
decided asks' wordings` with `restored=<n> copies=<n>`.
On the 2026-10-11 production dump (3,739 asks, 82,153 events) it restores 5 asks, each a block ask on a document of its own, and marks 0 copies owed, in 0.17-0.77 s:
the one other document holding one of those 5 blocks has an ask of its own under that id, so it is no copy, and the first boot of the release that carries it logs `restored=5 copies=0` and settles those 5 documents;
each whose block still asks the rewording gets the decided wording written back and logs `dispatch: wrote a decided ask's wording back into its
block`.
Each document's settlement runs the same statement over its own decided asks before it reconciles them, and marks the restored asks' copies owed the same way, so a rewording a task of the earlier release writes during the roll is undone by that document's next settlement on this release, which also writes the decided wording back into the block and settles its copies again.

A close by a release before the withdrawal left its issue's asks open, and a reopen by one left the asks a close withdrew resolved.
No migration writes the withdrawals, since the census refuses one that rewrites rows (Pre-deploy census, below);
code repairs them instead (`api.RepairIssueAsks`).
Every boot runs a pass, bounded at 30 s, and then every 10 minutes (`api.IssueAskRepairInterval`) one process runs another under the lease `issue-ask-repair`, bounded at 5 minutes, for the life of the process.
Each issue is repaired in its own transaction holding the issue's row:
a closed issue holding open asks gets them withdrawn exactly as a close withdraws them, attributed to the actor of its latest `issue.closed` (an issue with no such event is logged and skipped), so the asks left open on issues closed before the release are withdrawn naming each issue's earlier closer;
an open issue holding `withdrawn` asks gets them restored, attributed to the actor of the event that reopened it;
and a closed issue that holds open asks, or whose documents owe a settlement marked since the last pass (at boot, the last 10 minutes;
on the first interval pass, any), gets the close's final sweep in the same write of each document, which writes block `state` attributes only, never an ask row or a record.
The sweep's write leaves the document owed, and the document's settlement saves that write whether or not the issue is closed.
A restore leaves an approval request `resolved` when its covered document breaks the form of The Spec, as a reopen does (`PATCH /api/v1/issues/{key}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
Its reason names the findings.
A document whose stored history does not load is logged and left as it is, as the close leaves it.
Each record is dated when the pass writes it.
Both passes run on the dependencies that the routes run on (`routes.AppContext.APIDeps`).
So a pass reads the roots of The Spec (`DISPATCH_SPEC_ROOTS`) as a reopen does.
A pass logs `dispatch: repaired the asks of closed and reopened issues` with `withdrawn=<n> restored=<n>
swept=<n> left_resolved=<n>`; one that fails or runs out of time is logged, and the next pass repairs what it left:
each interval pass that listed its candidates moves the bound to one interval before its own start, and carries every issue it did not repair, failed or not reached, into the next pass.
The bound and the carried issues live in the memory of the process that ran the pass, not in the database:
when the lease moves to another process, that process's pass starts from its own bound and its own carried issues (on its first interval pass, no bound, so it sweeps every closed issue whose documents owe a settlement), and never sees the issues the other process carried.

While a release before this one serves beside it, a reopen made by a process of that release runs none of what this release's reopen does once a settlement of the closed issue's document has saved it:
no reopen mark (`docs.Service.MarkReopenOwedAskDocuments`), no move of the approval request and no carry of the approval to the version that settlement wrote (`docs.Service.FollowClosedIssueVersions`), and no deletion of the editors such settlements kept.
So a document that a closed issue's settlement saved waits for its next edit for the asks of its blocks that no settlement indexed, for the retraction of a restored ask whose block left it while the issue was closed, and for the move of its approval request or the carry of its approval.
Migration `20261115091510_doc_closed_edit_sources` creates `doc_closed_edit_sources`, the editor that a settlement of a closed issue's document credited, which this release keeps when that settlement deletes the document's pending row, and which the settlement after the reopen names on the ask events of the text that editor wrote (`docs.clearSettlementPending`, `docs.settlementPendingStatement`).
This release names that editor on no version that adds none of their text: a version that lists no one, whose latest edit source is only the kept editor, is written in the name of `SettlementActor` (`docs.settlementVersionCredit`).
The earlier release neither reads nor deletes the table:
a pending row that its reopen's write inserts names no editor, so the settlement after such a reopen names `SettlementActor` rather than the kept editor, whichever release runs it, and the kept editor stays until this release's next settlement of the document deletes it;
a pending row that a write of this release inserts before then, naming no editor of its own, names that kept editor, and a settlement of that row by the earlier release names that editor on its version too, since that release does not tell the kept editor apart.
The table is new and its foreign key cascades with the document, so no row is refused or rewritten, and its census answers `0`.

Migration `0092_refs_excerpts` adds three nullable columns to `refs` with no default (`excerpt_block_id`, `excerpt_text`, `excerpt_version`), a catalog change that rewrites no row, and the partial index `refs_excerpt_drift` over the rows whose `excerpt_version` is null:
the stored excerpt `GET /api/v1/references` answers a document mention with, which every version write fills and the reference-excerpt reconciliation fills for every row stored before it (`docs.Service.RunReferenceExcerptReconciliation`).
On the 2026-10-10 production dump the reconciliation's first pass filled 7,498 mentions of 2,150 documents in 248 s at `GOMAXPROCS=2`.
Its census answers `0`.

Migration `0094_issue_links` creates `issue_links`, the issues each issue waits on through `blocked_by`, and its target index, and re-states the `graph_edges` view with the `blocked_by` arm.
The table's two foreign keys take `SHARE ROW EXCLUSIVE` on `issues` for the migration's short transaction, so an issue write waits behind it while an issue read does not, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, so a reference read waits too.
It touches no row; its census answers `0`.

Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the table behind the Inbox's Reply rows, which `20261105093500` through `20261105093503` give its dismissal mark and the two indexes the Inbox list and the Dismissed view read.
`0095` creates the table, its partial index `user_threads_unread` and its `(thread_id)` index, the functions `user_threads_login`, `user_threads_record`, `user_threads_comment` and `user_threads_message`, and the trigger on `comments`;
`0096` adds the trigger on `asks` (`insert or update of answer`); `0097` attaches `user_threads_message` to `messages`.
Each trigger is its own migration, so its transaction holds that one table's `SHARE ROW EXCLUSIVE` alone:
a write to it waits behind the migration and a read does not.
`0098` seeds a row for every person and thread they wrote in, under `ACCESS SHARE` on `comments`, `asks`, `messages`, `issues` and `artifacts`, writing only `user_threads`;
every row starts read, its read mark moved to the newest reply already stored, so the deploy turns no stored reply into an unread one.
The triggers are live by then, so a write that lands while it runs on a thread whose participant already has a row is caught by the trigger, and the seed merges with it by taking the later of each time.
A participant the seed is still inserting has no row the trigger's update can see, and the seed's snapshot cannot see that write, so `0099` reads the same writes under `ACCESS SHARE` on `comments`, `asks` and `messages` and moves each row to any write by someone else newer than its `replied_at`, which makes it unread past its read mark;
it moves nothing backwards, and a write the seed saw stays read.
On a copy of the 2026-10-12 production dump (11,497 comments, 3,882 asks, 14,289 messages) the seed wrote 3,819 rows for three logins, all of them read, in 0.93 s, and `0099` ran in 0.11 s under the server's own runner and moved no row, taking `ACCESS SHARE` on the three tables it reads and `ROW EXCLUSIVE` on `user_threads` alone.
All five censuses answer `0`: `0095`-`0097` create functions and triggers and refuse or rewrite no row, and `0098` and `0099` write only the table `0095` creates.

Migration `0113_repo_projects_default_and_issue_repo` adds `repo_projects.is_default` and `issues.repo`.
From its release on, an issue sits at most 32 links below its root, and the API refuses a write past that (`409 PARENT_INPUT`);
the release before it did not, so `0113` refuses to apply while any issue sits more than 32 links below its root or in a parent loop, naming up to 20 of them and the repair:
`PATCH /api/v1/issues/<ancestor>` with `{"parent": null}`, on the release still running.
Its census counts the same issues.
It takes `repo_projects` and `issues` in `ACCESS EXCLUSIVE` before it counts and holds both to commit, so a write of the earlier release that commits while it waits is in the count.

**`0113` was deployed with no server of the earlier release running, and no release older than it is started over it again.**
That instruction was `0113`'s own, not the rule for `0114` and after:
`0113` is applied in production, and a release whose migrations are written to the rule above rolls (Running more than one process, above).
Its own deploy stopped the earlier release, or scaled it to zero, before the new release booted and migrated
— for that deploy, a Kubernetes Deployment's `strategy: Recreate`.
A failed deploy recovers forward, not by rolling the image back.
Only the new release's API holds the limit; nothing in the database does.
Boot has no check that refuses a schema newer than the binary knows:
the runner applies the versions it has not recorded and reads no other (`internal/dispatch/store/store.go`, `migrate`).
So an earlier release left serving after `0113`, or started again over it by a rollback, writes as it always did, and can build a chain past the limit again.
Such a chain, or one written by direct SQL, fails every read of its issues with `500`, a project's list included.
The API repairs an acyclic one: `PATCH` an ancestor that still reads (its `GET` answers `200`) with `{"parent": null}`.
The `PATCH` reads the issue it changes first (`api/issue_patch.go`), so a parent loop none of whose members reads, which only direct SQL can write, needs a database repair:
`update issues set parent_key = null where key = '<a member>'`.
The auto-deployer (`packages/envoy/deploy/README.md`) keeps both rules.
Compose stops and removes the old `dispatch` container before it starts the new one.
When a deploy fails, the auto-deployer stops the failed image and confirms the stop before it reads the schema, and when the schema has moved past the one the previous image runs against, it refuses to start that image again and exits `1` for a forward recovery.

Migration `0117_architecture_sources_per_repo` lets a project import its components from more than one repository.
`architecture_sources` gains `id`, which names a source within its project, and its primary key moves from `(project_key)` to `(project_key, id)`, with a unique index on `(project_key, repo)`, so a repository is a source of a project at most once.
`components` gains `source_id` and a foreign key on `(project_key, source_id)` to its source's row, `on delete cascade`, so deleting a source deletes its components.
Both columns are added with the constant default `0`, which rewrites no row, and the default is then dropped:
every existing source reads `id` 0, every existing component `source_id` 0 (its project's one existing source), and a source added later gets an `id` from 1 on.
It takes `architecture_sources` and `components` in `ACCESS EXCLUSIVE` first and holds both to commit.
Its census counts the components whose project has no source, the rows the foreign key would refuse:

```sql
select count(*) from components c
where not exists (select 1 from architecture_sources s where s.project_key = c.project_key);
```

Only direct SQL writes such a component: the importer writes components under their source's row lock, and deleting a source deletes its components.
A census that refuses on it is repaired on the release still serving, before the deploy, by deleting them:
`delete from components c where not exists (select 1 from architecture_sources s where s.project_key = c.project_key)`; then take the census again.

**`0117` was deployed with no server of the earlier release running:
deploy it that way, and never start a release older than `0117` over it again.**
A deployment still on a release before it crosses it once with Dispatch stopped, before it runs more than one replica.
The last such migration is `20261111210103` (below), and every release after it rolls.
Stop the earlier release, or scale it to zero, before the new release boots and migrates:
a Kubernetes Deployment's `strategy: Recreate`, which `envoy-infra:gcp:Dispatch` uses at its default one replica (`packages/envoy/infra/README.md`);
a deployment running more than one replica, which rolls, is scaled to zero first.
The compose auto-deployer above stops the old container before it starts the new one.
A failed deploy recovers forward, not by rolling the image back.
The earlier release does not work over the new schema, and nothing at boot stops it from serving:

- Its save of a project's source upserts `on conflict (project_key)`, which no unique index covers once `0117` commits, so Postgres refuses the statement and the save answers `500`.

- Its import takes one source row of the project as the project's one source, whichever row Postgres returns first.
  When the model changed, it deletes every component of the project, every source's, and inserts that source's components with no `source_id`, which has no default.
  A model holding a component fails on the not-null column and rolls back, and its failure record writes the error onto every source row of the project.
  A model holding none (no file in that branch's `.dispatch/architecture/`) commits the delete, and every source's components are gone.

- Its delete removes every source of the project and every component of the project.

Migrations `0118_embeddings_pending_since` and `0119_drop_embeddings_backfill_progress` move meaning search's coverage into the server (Search, below).
`0118` adds `embeddings.pending_since` (`not null default now()`:
when the row last became pending, which the coverage route's oldest wait reads;
a row pending at the migration takes its own `created_at`) and `embeddings.dead_model` (nullable:
the embedder identity the row was confirmed dead under), and replaces `embeddings_enqueue` so that a text change also starts the row's wait again and clears `dead_model`.
A row already dead at the migration records `us.cohere.embed-v4:0`, the Bedrock identity every earlier release embedded with, so a deployment that keeps Bedrock does not re-admit it, while a switch to Azure re-admits it once;
a row the earlier release confirms dead during the roll records none and gets the new release's attempts once.
Both columns are additive and the earlier release names neither: it inserts only through `embeddings_enqueue` or with an insert the default fills.
`0119` drops `embeddings_backfill_progress`, the checkpoints of the removed `backfill-embeddings` subcommand.
Dropping a table in the same release as the code that stopped using it is what the rule below forbids for a table a running build reads;
no server of any release read or wrote this one, only that person-run subcommand did, so the drop breaks no build still serving through the roll.
Both censuses answer `0`: `0118`'s updates write only the columns it adds, and `0119` drops nothing a running build still reads.

Migration `0120_artifact_reviews_event_seq` adds `artifact_reviews.event_seq`, the sequence of the `artifact.*` event each review appended on its document's owner, which `docs.QueueReview` writes in the transaction that appends the event and the approval read returns as `seq`.
It is nullable, so a review recorded before it reads with no `seq`, and the release before it, which names no `event_seq` in its insert, rolls beside it.
Adding a nullable column with no default writes the catalog alone, under `artifact_reviews`' `ACCESS EXCLUSIVE` lock for milliseconds;
it refuses and rewrites no row, and its census answers `0`.
Its `event_seq > 0` check is a second statement, added `not valid` as the rule below requires:
an inline check would read every row of the table while it held that lock, and `not valid` still refuses every row written or updated after it.
Nothing validates it later — every row below the migration carries no sequence at all — so the constraint stays `not valid` for good.

`0120` also creates `artifact_reviews_by_artifact_event_seq` on `(artifact_id, event_seq desc nulls
last, created_at desc, id desc)`, `docs.ReviewOrder` per document, so the newest-review reads (`docs.LatestApprovedReview`, `latestReviewBy`) take one index entry rather than sort every review of the document.
It is a plain `create index`, not `concurrently`:
this unmarked migration runs inside one transaction (`internal/dispatch/store/store.go`, `pgmigrate.Exec`), where `concurrently` cannot run.
The build takes no lock the migration does not already hold
— its `alter table` statements hold `artifact_reviews`' `ACCESS EXCLUSIVE` — and holds it while it reads the table's rows, which the census bounds by its 1 GiB limit;
the census still answers `0`, since the build refuses and rewrites no row.
`artifact_reviews_by_artifact` (`0014`, `created_at desc, id desc`) stays, because the release before `0120` orders by it while it serves.

The release before `0120` keeps serving beside it while the app Deployment rolls (below), and again for as long as a rollback lasts, and it inserts every review naming no `event_seq`.
Left null, such a review — newer than every sequenced one
— would rank below them all in `docs.ReviewOrder` (`event_seq desc nulls last`):
a person's approval an old pod wrote would read back as the changes requested before it, and a changes request an old pod wrote would be overridden by the approval before it.
So `0120` also adds a trigger, which the rule below allows a migration to add:
`artifact_reviews_event_seq`, a constraint trigger on `artifact_reviews` deferred to the commit, gives every review inserted without a sequence, by either release, the sequence of the `artifact.*` event its own transaction appended for it (its type, document and version, among the events on the owner that its transaction wrote, which the owner's row lock keeps the newest there until the commit).
An event is the transaction's own when it carries the transaction's `now()` and its row's `xmin` is the transaction or one of its subtransactions (`artifact_reviews_own_row`, which reads it through `pg_xact_status`, so a savepoint's event counts and another transaction's does not, even one that started in the same microsecond and so shares `now()`).
It is deferred because every release inserts a review before it appends the event.
Every row that carries no sequence was therefore committed before `0120`, whose `ACCESS EXCLUSIVE` lock waits out every transaction that has inserted a review, and every sequenced row is newer.
The trigger is on `artifact_reviews`, the table `0120` already locks, so the migration holds no second lock:
a trigger on `events` would need that table's `SHARE ROW EXCLUSIVE` while holding `artifact_reviews`, against a transaction that appended an event and then waits to insert a review (a carried approval), and the census holds every table a migration names to its 1 GiB limit.

`0120` is additive — a nullable column, a `not valid` check, an index and a trigger
— so rolling Dispatch back past it is an image rollback alone, with no schema to restore and no backup to take for it:
the release before it runs over the new schema unchanged, and the trigger gives every review that release writes its sequence.
The auto-deployer is the exception, by its own rule above: once the schema has moved it refuses to start the previous tag, and recovery there is forward.

Migration `0121_block_graph` creates the tables behind a document's blocks as graph nodes ("Reference graph" below):
`document_blocks`, `block_refs`, `document_block_versions`, `document_block_texts` and `document_indexed_versions`, each with a foreign key to `artifacts`, and `block_grammar_owed`, with their indexes, among them the partial `document_block_versions_owed` and `block_grammar_owed_enqueued` through which the block-index reconciliation reads what is owed.
It creates the trigger function `block_grammar_owe`, which no trigger calls until `0123`, and re-states the `graph_edges` view with two more arms:
a block's mentions and its `part_of` edge to its document.
The five foreign keys take `SHARE ROW EXCLUSIVE` on `artifacts` for the migration's short transaction, so an artifact write waits behind it while a read does not, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, so a reference read waits too.
Its one insert marks every document owed a block index in `document_block_versions`, a table it creates, and the server's reconciliation indexes them with no command run.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0122_artifact_versions_block_index_trigger` creates `document_block_versions_owe` and an `after insert` trigger on `artifact_versions` that marks a document owed a block index whenever any build inserts a version carrying markdown.
A version a build without the block index writes during the roll is then indexed by the reconciliation, and a block-aware build's own index of the version, later in the same transaction, settles the mark.
The trigger takes `SHARE ROW EXCLUSIVE` on `artifact_versions` alone, so a version write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0123_comments_block_grammar_trigger` attaches `block_grammar_owe` to `comments`, `after insert or update of body`, for a body that holds `#b-`:
a comment any build writes that may cite a block is owed an index with the block grammar, which a build that predates the grammar does not give it.
The trigger takes `SHARE ROW EXCLUSIVE` on `comments` alone, so a comment write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0124_asks_block_grammar_trigger` does the same for `asks`, `after insert or update of
question`, for a question that holds `#b-`.
Its trigger takes `SHARE ROW EXCLUSIVE` on `asks` alone, so an ask write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0125_messages_block_grammar_trigger` does the same for `messages`, `after insert or
update of body`, for an issue message (`issue_key` set) whose body holds `#b-`; a direct message is indexed by nothing, so it owes nothing.
Its trigger takes `SHARE ROW EXCLUSIVE` on `messages` alone, so a message write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0126_block_grammar_seed` owes the same index to every comment, ask and issue message already stored whose text holds `#b-`, read with the three triggers' predicates.
The triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks` and `messages` and writes only `block_grammar_owed`.
A write of a text it has already owed still waits until it commits, since that write's trigger meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two such texts in the reverse of the seed's order can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `0121`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `0127_asks_block_id_key` creates `block_id_key(id)`, the SHA-256 of a block id's UTF-8 bytes, written to be immutable so an index can use it, and rebuilds `asks_block_id_unique` (`0018`) and `asks_anchor_block_id_idx` (`0023`) under their names over it.
A B-tree entry holds at most 2704 bytes, and both indexes keyed the id itself, so an ask block or an ask anchored in a block whose incompressible id a browser's edit made longer failed its write, a settlement opening that ask included;
under the 32-byte key every such write is written.
`asks_block_id_unique` still keeps `(block_artifact_id, block_id)` unique under its name, and each index keeps the first column every read of it leads with, so the earlier release writes and reads through them as before.
Each drop holds `asks` `ACCESS EXCLUSIVE` until the migration commits, so every read and write of an ask waits while the two indexes build over its rows.
Each rebuild is a plain `create index`, not `concurrently`, which cannot run inside this unmarked migration's transaction (`internal/dispatch/store/store.go`, `pgmigrate.Exec`).
How long that wait lasts under production-scale data is unmeasured:
this entry claims no duration, since a run on a throwaway Postgres gives a number off other disks, another cache and no live workload, which a deployer must not plan a lock window by.
It refuses and rewrites no row: rows the old unique index held apart differ in their id, so they differ in its SHA-256.
Its census answers `0`.

Migration `0128_comments_anchor_block_id_key` rebuilds `comments_anchor_block_id_idx` (`0023`) over `0127`'s `block_id_key` the same way, so a comment anchored in a block whose id is any length is written.
Its own migration, so its transaction holds `comments` alone:
the drop holds it `ACCESS EXCLUSIVE`, and every read and write of a comment waits while the one index builds.
That rebuild is a plain `create index` too, not `concurrently`, for the same reason: the runner's one transaction cannot run it.
How long the wait lasts under production-scale data is unmeasured here as well, and this entry claims no duration.
It refuses and rewrites no row; its census answers `0`.

Migration `0129_document_edit_notices` creates `document_edit_notices`, one row per document holding a person's pending edit notice:
the versions its quiet window spans, every person who wrote one, the actor the notice's event carries and when the window ends.
A settlement of a person's browser edit opens or moves the row in its own transaction, and the leased edit-notice sweep deletes each due row and appends its `artifact.human_edited` event in the same transaction, so a notice still pending when a process stops is sent by either process's next sweep.
A settlement of a closed issue's document opens no row, and when it writes a version it deletes the document's row, so neither a reopen inside the quiet time nor the first notice after the reopen reports the edits that it saved.
The migration also adds `doc_settlements_pending.last_person`, the latest person sender of the document's pending edits, which names who edited last.
The table is new and the column a plain nullable add, so no row is refused or rewritten and its census answers `0`;
the foreign key takes `artifacts`' lock for the length of the migration, and the alter waits for `doc_settlements_pending` within the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).

Migration `0130_comments_written_version` adds `comments.written_version`, the version of its document current when a comment was written on it without an anchor (the comment's graph node's `parent_version`, [Reference graph](../../../../../docs/site/src/content/docs/dispatch/server/reference-graph.md)), and a `before insert` trigger that sets it to the highest `artifact_versions.number` of the document on every comment with `artifact_id` set and `anchor` null whose insert names none, so the earlier release's inserts during the roll record it too.
The column is nullable with no default, a catalog change that rewrites and scans no row;
its own migration, so its transaction holds `comments` `ACCESS EXCLUSIVE` alone, for milliseconds.
It refuses and rewrites no row; its census answers `0`.

Migration `0131_asks_written_version` does the same for `asks`:
its trigger sets an approval ask's `written_version` to `approval.version`, the version the request names when it opens, which stays while the row's `approval.version` moves with later versions, and that of an ask with `artifact_id` set, `anchor` null and `block_artifact_id` null to the highest version of its document.
Its own migration, so its transaction holds `asks` `ACCESS EXCLUSIVE` alone, for milliseconds.
It refuses and rewrites no row; its census answers `0`.

Migration `0132_component_facts` creates `component_facts`, when each component was made and last changed and the digest of its own fields at its last recorded change, keyed `(project_key, id)` as `components` is, which every import keeps from then on ("Reference graph" below).
Its foreign key to `projects` cascades, and it has none to `components`, whose rows every import deletes and inserts again.
Its one insert seeds a row with all three null for each component already stored: when those were made or last changed was never recorded.
It reads `components` under `ACCESS SHARE`, and the foreign key takes `SHARE ROW EXCLUSIVE` on `projects` for the catalog change.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0133_comments_written_version_backfill` fills `written_version` on the comments with `artifact_id` set and `anchor` null stored before `0130`'s trigger:
each takes the highest version of its document created at or before it, the only record those rows have, so a comment written while a version's transaction was still open can name that version.
A comment the trigger recorded keeps its value, one on a document with no version that old keeps null, and no update trigger fires.
It takes `comments` `EXCLUSIVE` before it writes a row, as `0089` takes `issues`, so no write that locks two of its rows in another order deadlocks with it:
every read goes on, and every comment write waits until it commits.
Its census answers `0`: it fills a column only this release reads and changes no value any reader had, and it cannot name the column, which does not exist when the census is taken.

Migration `0134_asks_written_version_backfill` does the same for `asks`, holding `asks` `EXCLUSIVE`:
an approval ask takes `approval.version` of its `ask.opened` event (the type list of `events_ask_payload_id`, `0030`, lets the lookup read that index), the version the request named when it opened, and keeps null without one;
another ask with `artifact_id` set, `anchor` null and `block_artifact_id` null takes the highest version of its document created at or before it, as `0133` reads a comment's.
Its census answers `0` for the same reasons.

Migration `0135_server_processes` creates two tables:
`server_processes`, the registry of live server processes, and `server_build_announcements`, each build the fleet has announced as `server.started` (Running more than one process, above).
It reads, locks and rewrites nothing that exists, and the release before it neither reads nor writes either table, so that release runs over the new schema unchanged and the census answers `0`.
Migration `20261115051200_server_build_announcements_tuple_kinds` later adds `tuple_kinds` to `server_build_announcements`, a nullable `text[]` with no default: the relation kinds the announced build writes as tuples, from which the release that deletes an old arm of `graph_edges` reads whether the release a rollback would reach answers that arm's kinds from the store too.
A row a build of an earlier release inserts names only `commit` and lists no kinds, which is true of it; the column rewrites no row, the release before it never reads it, and its census answers `0`.

Migration `0136_dashboard_assets` creates `dashboard_builds`, `dashboard_assets` and `dashboard_build_assets`, where every server process publishes its dashboard build's assets at boot and from which it answers a page of another build that asks it for that build's chunks (`internal/dispatch/dashboard`).
It creates tables and touches no row; its census answers `0`.
The release before it never reads or writes these tables, so it serves beside `0136` unaffected while both run
— its own pages are served from its own image, as before
— and rolling Dispatch back past `0136` is an image rollback alone, with no schema to restore:
the tables are left for the next release that carries them, whose boot prunes what no build still needs.

Migration `20261130115613_dashboard_builds_last_live` adds `dashboard_builds.last_live_at`, when a server process of the build last left the registry, and a statement trigger on `server_processes` that stamps it for every build a delete takes a row of: a deregistration, or the prune of a process gone without one (`processes.PruneAge`, which stamps it ten minutes or more after the process left, never earlier).
The live socket's retirement reads it to count its hour from when the fleet last served another build (`GET /ws/live` in the `internal/dispatch/api` package documentation).
The column is a plain nullable add, a catalog change that rewrites no row, and `create trigger` takes `SHARE ROW EXCLUSIVE` on `server_processes`, a few rows, for the migration's short transaction, so a heartbeat waits behind it;
it refuses and rewrites no row, and its census answers `0`.
The release before it names its columns in every statement on `dashboard_builds` and never reads the new one, and the trigger stamps that release's builds too as their processes leave, so the two roll side by side; rolling back past it is an image rollback alone.

Migration `0137_request_keys` creates `request_keys`, the one record of every keyed write (Keyed writes, below), and its two indexes:
`request_keys_created_at`, for the sweep that deletes a key past its 24 hours, and the partial `request_keys_owed_sends` (`created_at`, over rows with no answer yet whose recovery point names a message), for the delivery sweep's read of a keyed send whose process died before its first attempt.
It is a new table that touches no row, which the release before it neither reads nor writes; its census answers `0`.
It follows `0129_document_edit_notices`, `0130_comments_written_version`, `0131_asks_written_version`, `0132_component_facts`, `0133_comments_written_version_backfill`, `0134_asks_written_version_backfill`, `0135_server_processes` and `0136_dashboard_assets`, which already use the preceding migration numbers.
From its release on, nothing reads or writes `broadcast_idempotency_keys` (`0055`), the broadcast's own key table before it;
it was kept through that release so a deploy of it could roll back, and `0141_drop_broadcast_idempotency_keys` drops it in a later release.

Migration `0138_pending_delivery_indexes` adds two partial indexes, `message_deliveries_pending` and `comment_deliveries_pending`, on the delivery attempts still pending, which the delivery sweep reads every minute (Keyed writes, below).
It reads, refuses and rewrites no row, and the release before it neither reads nor depends on them; its census answers `0`.
Each build holds its table's writes (a `SHARE` lock) for as long as it reads the table once.

Migration `0139_related_checks` adds three tables for the related-item check, which this release makes search by meaning first and by the project's rarest words.
`related_checks` holds one row per check of an issue, an ask or a decision block a document edit adds, written by the check itself once it has answered (a check that ran out of time, or whose request ended first, included;
the no-write related route records nothing):
its project and source, the actor, the outcome (`found`, `none` or `not_made`), how it searched (`meaning_and_keywords` or `keywords_only`, none when not made), the reason it was not made (`timeout` for the check's own allowance running out, apart from `cancelled` for the request that ran it ending first:
its client leaving for a write sent without an `Idempotency-Key`, the keyed run's own 10-minute bound for a keyed one) or searched by keywords alone, the lexemes it searched for, its keyword, meaning and total milliseconds and how many items it listed.
`search_term_stats` (how many of a project's searchable items hold each lexeme) and `search_term_totals` (how many searchable items the project has, and when they were counted) are the statistics the check picks its keywords from;
the term-statistics refresh, added with it, rebuilt a project's rows whole at boot and every 10 minutes, where `20261101182508`-`20261101182522` have it apply what changed, and the check only reads them.
Every row names its project with `on
delete cascade`, and a check's row also cascades from its issue, document or ask.
The tables are new, so the migration rewrites and refuses no row and its census answers `0`;
its foreign keys take the referenced tables' locks for milliseconds, as `0070`'s did.

Migration `0140_issue_embedding_spec` makes an issue's meaning-search text its title and its spec:
`issue_embedding_text(title, spec)` is the title, a blank line and the markdown of the latest version of the issue's primary document, or the title alone when that markdown is empty or only white space.
It replaces the function of `0073`'s issues trigger, which still fires on an insert or a title change, and adds a trigger on `artifact_versions` that queues the issue again when a new version of its primary document is written.
Replacing a function's body locks no table, so the migration takes `artifact_versions`' lock alone, for its trigger, as `0073`–`0077` each take one table's.
The coverage pass (Search, below) builds the same text, so an existing issue, whose row holds its title alone, is queued again by the first pass once an embedder runs and re-embedded at its title and spec;
nothing is re-embedded by the migration itself, and its census answers `0`.
While the release before it still serves, its coverage pass points those rows back at the title alone, and each pass of either release queues them again, so a roll that spans passes embeds some issues more than once;
a deployment with no embedder runs no pass and sees none of this.

Migration `0141_drop_broadcast_idempotency_keys` drops `broadcast_idempotency_keys`, the contracting half of `0137`:
a deploy that carries it can no longer roll back to a build from before `0137`, whose broadcast send writes that table.
It reads no row; dropping the table takes `ACCESS
EXCLUSIVE` on `broadcasts` too, because the table's foreign key puts triggers there, so a broadcast read or send waits for the instant the migration's transaction lasts.
Its census answers `0`.
It follows `0139_related_checks` and `0140_issue_embedding_spec`, which already use the preceding migration numbers.
Migrations `0145_events_person_words` and `0146_comment_deliveries_session` add two partial indexes for `GET /api/v1/agents/{session_id}/answers` (`sessionanswers.List`, see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), which every agent host reads on every model request.
`0145` created `events_person_words` on `events (created_at desc, id desc)` where the actor is a person and the type is `ask.answered`, `comment.created`, `message.created` or `message.answered`, and `20261111002445_drop_events_person_words` drops it:
the route reads a fifth type now and takes that window through `events_person_words_with_declines` (`20261111002444`, below) instead.
Through either of those indexes, the releases before `20261125131000` read the window's human events of those types, newest first, and kept those whose `published_destinations` hold the session's own topic.
A GIN index of `published_destinations` over every event would find the session's events directly, but the outbox appends each topic it published an event to that array, and every such append would then also write the new element's entry into the index:
a write load every outbox append would pay for a read only this route makes.
That holds for an index of every row, and not for the partial GIN index `20261125131000` creates (below), which takes an entry only for a person's event of the five types.
`0146` creates `comment_deliveries_session` on `comment_deliveries (session_id, created_at desc)` where `session_id` is not null:
the route reads the session's mentions created since an hour before its window as one range of it.
Each of these two was a plain `create index` inside the runner's transaction, so it held `SHARE` on its table while it built: writes to it wait, reads do not.
On a local Postgres 17 (two CPUs, `maintenance_work_mem` 64 MB) with `events` seeded to 1,000,000 rows (421 MB with its indexes, 126,541 of them in the index), `0145` built in 0.66-1.13 s over three runs and `0146` in 0.11-0.14 s on 50,003 deliveries.
Both censuses answer `0`: an index build refuses and rewrites no row, and the census report already counts and sizes each table it reads.

Migration `20261111002444_events_person_words_with_declines` creates `events_person_words_with_declines` on `events (created_at desc, id desc)` where the actor is a person and the type is `ask.answered`, `comment.created`, `message.created`, `message.answered` or `ask.resolved`, and `20261111002445_drop_events_person_words` drops `0145`'s index behind it.
The answers route lists a decline now — an ask a person chose not to answer — which it reads from the `ask.resolved` events whose `published_destinations` hold the session's own topic, so its read names five types and the four-type index cannot serve it at all.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`):
`events` is the largest table a deployment holds and grows with every write Dispatch makes, so the `SHARE` a plain build holds — which blocks every write to the table for as long as one read of it takes — grows with the table.
The drop lands in the same release because a read of four types implies the five-type predicate:
the release before this one reads `ask.answered`, `comment.created`, `message.created` and `message.answered`, a subset of the values the wider index is partial on, and Postgres proves that implication, so the wider index serves that build's read for as long as it keeps serving requests (`api.TestTheAnswersListHoldsADeclineForEachSessionItReached` explains both reads over a seeded `events` table and holds each to an index scan of it).
`drop index` takes `ACCESS EXCLUSIVE` on `events` for the instant it unlinks the index, inside the runner's transaction, so every read and write of an event waits behind it for that moment, and it reads no row of the table.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `events`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot, so one failed build stops no later boot.

Migration `20261125131000_events_person_words_destinations` creates `events_person_words_destinations` on `events using gin (published_destinations, created_at) with (fastupdate = off)`, partial on the predicate of `events_person_words_with_declines`: a person's event of the five types.
The answers route (`sessionanswers.List`) tests the session's topic with `published_destinations @> array[<topic>]`, which GIN's `array_ops` serves, where no GIN operator class serves `= any`;
the column is `not null` (`0020_outbox_retry`), and for an array that is not null the two tests hold for the same rows.
So one index condition holds both the session's topic and the window's start, and on a database of production's size and shape the read reads through it only the session's events in its window: no event that only other sessions' topics received, and no delivery to the session older than the window.
Where the window holds far fewer of a person's events, the planner can read them all through `events_person_words_with_declines` and keep the session's, because that read costs fewer buffers there; it is still bounded by the window.
`events_person_words_with_declines` stays for two reasons: this release's read takes it on such a window, and a pod of the release before tests `= any` and reads through it while this release rolls out.
The index takes entries only for a person's event of the five types, at its insert and when the outbox writes the event's array, so the outbox's writes of every other event write nothing to it.
`fastupdate` is off: with GIN's pending list on, every search also reads the whole list beside the index, this read runs on every model request of every agent host, and the inserts that match the predicate are few, so each of them writes its entries into the index at once.
The operator class of `created_at` in a GIN index is `btree_gin`'s, which migration `20261125125703_btree_gin` creates, and a deploy applies `20261125125703` before the deploy that applies this migration:
a pending migration that creates an extension takes the concurrent index exemption from every later pending migration, so the census refuses this build beside it while `events` is above the table limit ("Pre-deploy census" below).
The build runs `concurrently`, outside the runner's transaction, for the reason `20261111002444` gives, and a start applies it before it serves, so its build is time the server is down at the deploy that carries it.
Its census answers `0`.

Migration `20261125131100_events_backlog_moves` creates `events_backlog_moves` on `events (issue_key, seq)`, partial on the conditions `backlogMoveLateral` (`internal/dispatch/api/priority_queries.go`) writes on the event: `type = 'issue.updated'`, `payload->'changed' @> '"status"'::jsonb` and `payload->>'status' in ('icebox', 'backlog')`.
That lateral reads when an issue in `backlog` or `icebox` was moved there, for the second fault of `GET /api/v1/priorities` and for the listing's `?moved=true`.
Postgres uses a partial index only where the query's conditions imply its predicate, so the predicate is written as the lateral writes its conditions and the lateral's text does not change;
a change to `model.IssueStatusesParked` needs a new index whose predicate holds the new list.
Through the index the lateral reads the issue's moves backwards from the newest and stops at the first, where before it read every event of each issue in backlog or icebox and sorted them.
It is built `concurrently` too, after `20261125125703`, and a start applies it before it serves, so its build adds to the time the server is down at the deploy that carries it.
Its census answers `0`.

Migration `20261125143901_issues_last_event_at` adds two nullable columns to `issues`, `last_event_at` (`timestamptz`) and `last_event_at_seq` (`bigint`), with no default and no check: the time and the seq of the issue's newest event.
An event append writes both in the `update issues` that advances `last_seq` (`QueueAppendWithLogins` in `internal/dispatch/events/broker.go`), and `GET /api/v1/priorities` takes each member issue's newest event from them where `last_event_at_seq` equals `last_seq` (`priorityReadQuery` in `internal/dispatch/api/priority_queries.go`), reading no event.
Where the two differ or the pair is null, the read probes the event of `last_seq` through `events_issue_key_seq_key`, so its answer is the same before the fill, in a roll and after a rollback.
Its `alter table` writes only the catalog: it reads no row and rewrites none, and holds `ACCESS EXCLUSIVE` on `issues` for the catalog write alone, under the runner's `lock_timeout`.
The release before names its own columns of `issues`, so it serves on this schema; an event it appends leaves the pair behind `last_seq`, and the read probes that row.
Its census answers `0`.

Migration `20261125144002_issues_last_event_at_backfill` fills that pair once, in one `update`, on each issue whose `last_seq` names an event and whose pair does not name it, from the issue's event of `last_seq`.
It takes a row lock on each issue it writes, and skips each row another transaction holds (`for no key update skip locked`), so it waits on no request's write and is in no deadlock cycle with one.
A row it skipped keeps its pair as it was, and the read probes that row until the row's next append fills the pair.
Its census answers `0`: it writes only the two columns `20261125143901` adds in the same release, so it changes no value any reader had, and it cannot name them, since they do not exist when the census is taken.

Migrations `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and `20261203101734_priority_members_fill` store the `advances` membership that `GET /api/v1/priorities` otherwise walks on every request, the walk from each asserted `advances` relation down `issues.parent_key`.
`priority_members` holds one row for each priority and each issue its walk reaches: `own` where the issue's own newest `advances` tuple for that priority asserts it, `inherited` where an issue 1 to 32 links above it along `parent_key` does, and a row exists exactly when one of the two holds.
It keeps the pairs of a priority that has gone, which the reads leave out as they leave out its relations, and it declares no foreign key, so the census sizes no other table for it.
`20261203101732` creates the table, its index on `issue_key`, the functions `priority_members_lock` and `priority_members_recompute`, and two deferred constraint triggers on `issues`: after an insert with a parent, and after an update that changes `parent_key`.
`20261203101733` creates the deferred constraint trigger on `priority_tuples`, after an insert of an `advances` fact.
`priority_members_recompute` is the table's one writer: each trigger calls it at the commit of the write that fired it, for the subtree of the issue the write names, and the boot fill below calls it for each batch of issues; no Go code writes a row and no script reconciles the table.
It takes `priority_members_lock`, one advisory transaction lock, before it reads a source row, so two writes that each change what the other's recompute reads are recomputed one after the other, and it refuses to run under REPEATABLE READ or SERIALIZABLE, whose snapshot would not see a write committed while it waited for that lock.
An event append's update of `issues` sets no `parent_key`, so it fires no trigger.
Each trigger migration takes `SHARE ROW EXCLUSIVE` on its one table, which waits for that table's writers and for no reader, under a 500 ms `lock_timeout`, and no `ACCESS EXCLUSIVE` lock on any existing table.
The two tables' triggers are two migrations because a priority write locks `priority_tuples` and then `issues`, and an issue write `issues` and then `priority_tuples`: one migration that held the lock of one table while it waited for the other would wait for a write that waits for it, until its `lock_timeout` ended the attempt (`TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` in `internal/dispatch/store`).
`20261203101734` creates `priority_members_fill`, the fill's one progress row: its cursor, `done`, and `migration_xid`, the migration's own transaction id, later than the commits of both trigger migrations.
Every statement of the two trigger migrations is catalog-only, so the census exempts them from its table-size limit, and `20261203101734` locks only the table it creates (`TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables`).
Each census answers `0`.

The fill, `store.FillPriorityMembers`, writes the membership of the issues and relations stored before the triggers existed; every process runs it in the background from boot (`api.RunPriorityMembersFill`), with no lease.
Before its first batch it waits until every write transaction older than `migration_xid` has ended (`pg_snapshot_xmin(pg_current_snapshot())` past it), so a write that began before a trigger existed is visible to it and none is missed.
That wait counts the write transactions of every database on the Postgres server, not this database's alone, so a long write in another database on the same server holds the fill back until it ends.
Each batch is one short transaction on the shared pool that takes `priority_members_lock`, then the progress row `for update`, recomputes the next 500 issues above the cursor in key order (`store.PriorityMembersBatch`), moves the cursor and commits; the batch that finds no issue left sets `done`, so two processes share the batches and each stops once `done` reads true.
It logs `dispatch: the priority_members fill began` with its cursor and batch size, `dispatch: the priority_members fill is filling` every 30 s while it runs, and `dispatch: the priority_members fill finished` with its issues, batches and duration.
A pass that has to wait for older transactions also logs `dispatch: the priority_members fill is waiting for transactions older than the migration` once, and a pass that finds the record done logs `dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership` and reads nothing else.
A failed pass is logged at ERROR and runs again about 30 s later; a progress row that is gone stops it for good.

Once the fill's record reads `done`, the full read and the summary of `GET /api/v1/priorities` and `GET /api/v2/priorities` take their member issues from `priority_members` (`priorityReadQuery`, `prioritySummaryQuery` in `internal/dispatch/api/priority_queries.go`).
Until then, and at a cut (`as_of`), they send the walking statements, and the two paths answer the same bytes (`TestThePrioritiesReadAnswersAsTheMergeBaseAnswers` in `internal/dispatch/api`).
A process reads the record at its first priorities read, again at most once a second while it reads not done, and keeps a done answer for its life.
`graphcensus.CensusPriorityMembers` compares the table with the read's own walk (`prioritystore.AdvancesMemberWalk`) in one repeatable-read transaction: it prints `census: priority_members table=N walk=N table_md5=… walk_md5=… only_in_table=N only_in_walk=N`, up to 20 rows of each kind of difference, and then `census: priority_members ok` or `census: priority_members REFUSED (N difference(s))`.
The tests run it; the `census` subcommand does not.
A rollback to the release before leaves the table, its functions, its triggers and the progress row in place: that release neither reads nor fills the table, its writes still fire the triggers, which keep the rows right, and a fill it cut short resumes from its cursor once this release boots again.

Migration `0147_message_deliveries_session_created` created `message_deliveries_session_created` on `message_deliveries (session_id, created_at desc) include (message_id)` where `state` is `sent`, for the same route's read of the session's sent message deliveries created since an hour before its window, and `20261114081436_drop_message_deliveries_session_created` drops it:
the route reads queued deliveries too now and takes that window through `message_deliveries_session_taken` (`20261114081435`, below) instead.
`message_deliveries_session` (`0051`) keys `session_id` alone, so through it that read fetched the session's whole delivery history and filtered it by time:
a long-lived session that receives every broadcast copy read all of its deliveries on every model request.
`0147`'s index held only the read's sent rows and carried the one column it returned, so the read was an index-only scan of the window's range, and a cached generic plan, which knows neither the session nor the window, chose it too:
costed as a plain `(session_id, created_at desc)` index it came within a percent of `0051`, which the generic plan kept.
`0051` stays for the conversation window, which reads every delivery a session ever received.
On the seeded database above, with one session given 60,003 sent deliveries (1,019 since an hour before its window), the read of them went from 58,984 rows fetched and discarded (798 buffers, 20-22 ms) to an index-only scan of the 1,019 (11 buffers, 0.3-0.4 ms), in the custom and the generic plan alike;
the index built in 0.34-0.52 s over three runs on 110,003 deliveries.
A plain `create index` inside the runner's transaction, it held `SHARE` on `message_deliveries` while it built: writes to it waited, reads did not.
Its census answers `0`.

Migration `20261114081434_delivery_queued_state` adds the fourth delivery attempt state, `queued`: the Envoy listener took the message and stored it for a session it knows and that is not running, which reads it when it runs again.
It drops `comment_deliveries_state_check` (`0039`) and `message_deliveries_state_check` (`0046`) without `cascade` and adds each back `not valid` with `queued` beside `pending`, `sent` and `failed`, so no stored row is read:
no row can fail a check wider than the one it was written under.
It adds `message_deliveries.connected_only`, a nullable `text` column with no default whose one other value is `connected_only` (its own check, also `not valid`), set on every attempt of a message whose request asked the listener for a session that is running now:
attempt 1 records the request's `connected_only`, and every later attempt of the message inherits attempt 1's value.
No row records the switch rule: every send of a person's own Send or Aside, not one an agent wrote for them, on no issue, no broadcast's copy, whose body is one `/model <value>` or `/effort <value>` line asks it whatever its row holds (`isSessionSwitch`, `deliverMessageResuming`), so a switch an earlier release stored with no flag is held to a running session on its Retry, Use Aside instead or resume too, and every other message, a BTW and an agent's message for its person among them, is queued.
The release before this one writes only `pending`, `sent` and `failed` and never names the column, so the two builds run against the widened schema at once.
Each statement is one of the census's catalog-only `alter table` forms, so the census exempts the migration from its table size limit at any size, and each takes `ACCESS EXCLUSIVE` on its table for its catalog write alone.
Its census answers `0`: it refuses and rewrites no row.
Rolling back past it is an image rollback alone while no row carries `queued`; once one does, the checks have to be widened again by hand before an earlier set is restored.

Migration `20261114081435_message_deliveries_session_taken` creates `message_deliveries_session_taken` on `message_deliveries (session_id, created_at desc) include (message_id, state)` where `state` is `sent` or `queued`, and `20261114081436_drop_message_deliveries_session_created` drops `0147`'s index behind it.
The answers route reads a session's queued message deliveries beside its sent ones, so its read names two states and `0147`'s `sent`-only index cannot serve it at all.
The index carries `state` beside `message_id` because Postgres drops an index predicate's clause from a scan only where the query's clause and the predicate imply each other, so over two states it keeps the read's own `state in ('sent', 'queued')` as a filter, which an uncarried column would turn into a heap read of every row the scan found.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`):
`message_deliveries` grows with every message and broadcast copy Dispatch sends, and a plain build holds `SHARE` on it, which blocks every write, for as long as one read of the table takes.
The drop lands in the same release because a read of `sent` alone implies the two-state predicate:
the release before this one reads `state = 'sent'`, and the wider index carries every column that read returns, so the planner reads it index-only through the wider index for as long as that build keeps serving requests.
`drop index` takes `ACCESS EXCLUSIVE` on `message_deliveries` for the instant it unlinks the index, inside the runner's transaction, and it reads no row of the table.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `message_deliveries`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot, so one failed build stops no later boot.

Migration `0142_item_blocks` creates the tables behind the blocks of a comment or message as graph nodes ("Reference graph" below):
`comment_blocks`, `message_blocks`, `comment_block_texts`, `comment_block_state`, `message_block_state`, `comment_block_refs` and `message_block_refs`, each with a foreign key to `comments` or `messages` that cascades, with their indexes, among them the partial `comment_block_state_owed` and `message_block_state_owed` through which the block-index reconciliation reads what is owed.
It adds the nullable `replies_to_block` to `comments` and to `messages`, a catalog change that rewrites and scans no row, with a partial index on each.
It creates the trigger function `item_blocks_owe`, which no trigger calls until `0143`, and re-states the `graph_edges` view with six more arms:
a current block's `part_of` edge to its comment or message, the links a current block holds, and a reply's `replies_to` edge to the block it names, under the storage kinds `comment_block` and `message_block`, which a build without them skips as unknown kinds.
Adding the columns holds `comments` and `messages` `ACCESS EXCLUSIVE`, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, for the migration's short transaction, so every read and write of a comment or message, and every reference read, waits behind it.
It writes no row: the state rows are seeded by `0143` and `0144`, after their triggers.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0143_comments_item_blocks_trigger` attaches `item_blocks_owe` to `comments`, `after
insert or update of body`: a comment any build writes is owed a block index (`comment_block_state.owed_at`), which a block-aware build clears by indexing the comment in the same transaction, so a comment a build without the index writes during the roll, or after a rollback, stays owed until the reconciliation indexes it.
In the same transaction it then owes an index to every comment already stored, reading `comments` once.
The trigger takes `SHARE ROW EXCLUSIVE` on `comments` alone until the commit, so a comment write waits behind it, while a read does not, and no comment is written between the trigger and the seed.
Its census answers `0`: the one table it writes is `0142`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `0144_messages_item_blocks_trigger` does the same for `messages`, `after insert`, a direct message included (no release of that build edited a message), and owes an index to every message already stored, reading `messages` once.
Its trigger takes `SHARE ROW EXCLUSIVE` on `messages` alone, so a message write waits behind it while a read does not.
Its census answers `0` for the same reasons.
Migration `20261110224508_post_corrections` replaces that trigger with `after insert or update of body`, the comment twin of `0143`'s, so an edited message is owed a block index as an edited comment is.

Migration `0148_asks_anchor_artifact_id` creates `asks_anchor_artifact_id`, an index over the asks whose `anchor` is set of `case when anchor->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (anchor->>'artifact_id')::uuid end`:
the uuid cast `comments_anchor_artifact` (`0032`) indexes, guarded by the form every server-written anchor carries, since an unguarded cast would fail the boot over an anchor an earlier release could store.
Settlement's sweep reads through it the marks a document's asks record, by the anchor's document alone, so an ask that also names an ask block on another document (`block_artifact_id`) keeps its mark on the document its anchor names.
Building it takes `SHARE` on `asks`, so ask writes wait for the build; it rewrites no row and refuses none, so its census answers `0`.
An anchor whose artifact id is not a lower-case document id is left out of the index, which costs the read nothing
— its text comparison never matched such a spelling either — and each boot logs the count of those asks with a warning when there are any.
The release before it never reads the index and serves beside it unchanged, except that its sweep still drops the mark of an ask holding both columns (no such row is written today), and rolling Dispatch back past `0148` is an image rollback alone:
the index is left for the next release that reads it.

Migration `0150_dpop_proofs` creates `dpop_proofs`, the record of every RFC 9449 DPoP proof Dispatch has accepted, and its expiry index.
A caller presenting an access token the secrets broker issued signs a fresh proof of that token's key for each request (`internal/ciphertoken`), and the row keyed on the proof's `jti` and normalized `htu` is what refuses the same proof presented twice;
the maintenance pass deletes every record past its proof's acceptance window beside the idempotency-key sweep.
It is a new table that touches no row, which the release before it neither reads nor writes; its census answers `0`.

Migration `20261028195714_doc_compaction_owed` creates `doc_compaction_owed`, the documents with rows a compaction could fold, which the hourly compaction sweep reads in place of a scan of `doc_updates`:
every append names its document there in the statement that inserts its row once that row is not the document's first, and a compaction that leaves no row above its fold point, a rebuild, a delete and the sweep (for a document with no row after its first) remove it, each under the document's lock.
It has no foreign key, so no append that names a document locks `artifacts`.
Its one insert names every document holding more than one row;
it reads `doc_updates` under `ACCESS SHARE` and writes only the table it creates, so `doc_updates`, which may be past the census's 1 GiB limit, is not a table it touches.
The release before it neither reads nor writes the table:
a document only that release appends to during the roll is compacted by the new release's queue on its next append or load.
It refuses and rewrites no existing row; its census answers `0`.

Migration `20261101143201_duty_holds` creates `duty_holds (name, holder, token, expires_at)`, one row per name a process holds by renewing it (`duty.Hold`):
the events outbox's publisher holds `dispatch-outbox` there, and each delivery intake holds one name per durable (Running more than one process, above).
`expires_at` is always the database's `now()` plus the hold's TTL, so a lapse is judged on the database's clock and never on two hosts' wall clocks.
`token` is free text the holder records: the outbox's host and process id, and an intake's deliver subject, or `<subject> start=<seq>` while a take-over is pending, from just before the take-over deletes the durable until it has created it again at stream sequence `<seq>` (`delivery/held_durable.go`, `intakeHoldToken`).
A release deletes the row and notifies `dispatch_duty_holds` with the name in one statement, which wakes a standby at once.
It creates a table and touches no row, and the release before it neither reads nor writes it; its census answers `0`.
Its identifier is the UTC moment it was created, as every migration added since the numbered series closed is (Database migrations, above).

Migration `20261118020802_github_read_attempts` creates `github_read_attempts`, the newest attempt of each GitHub read Dispatch makes under a lease, which `/healthz` answers as `github` (see `cmd/dispatch` command documentation).
The key is `read`, and a check holds it to the four names `webhook_redelivery`, `architecture_import`, `delivery_reconcile` and `ci_reconcile`.
`at` is when the attempt was recorded, by the database's clock, `succeeded` whether it sent requests to GitHub and noted no failure, and `cause` the text of its first failure, at most 1,024 bytes;
two checks hold `cause` to that length and null exactly when `succeeded` is true.
The loop that holds a read's lease writes that read's row over the one before it when its pass ends (`store.GitHubReadAttempts.Record`), and a row trigger notifies `dispatch_github_read_attempts` with the read's name at each write, which refreshes every process's copy of the record (Background loops, above).
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261117100000_issue_facts` creates `issue_facts`, one row of each issue's stored Legion facts per project and issue (`internal/dispatch/legionfacts`; Background loops, above, says who writes it, and `GET /api/v1/projects/{key}/legion/board` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) says who reads it), with `issue_facts_closed` on `(project_key, closed_at desc)`, `issue_facts_root` on `(project_key, root_key)`, `issue_facts_written_build` on `(project_key, written_build)` and the partial `issue_facts_merged` on `merged_at`, and `issue_facts_cursor`, the facts consumer's positions in the event log, the Legion state intake's observations and the change log, and the row `stamped_builds_roll`, whose `at` is the last moment a pass found two stamped builds serving at once.
Migration `20261117100003_issue_facts_computed` creates `issue_facts_computed`, the build that last read each project whole (`main.buildCommit`, or the process's own build name where the image build stamped none).
Migration `20261117100007_issue_filings` creates `issue_filings`, each issue a Legion session filed, with its filer's role, issue and phase, its class and its current tree root, and `issue_filings_day`, `issue_filings_filer` and `issue_filings_written_build`.
Migration `20261117100001_delivery_changes_pending` creates the change log's outbox, `delivery_changes_pending`, with the function `delivery_changes_drain` that moves its rows into `delivery_changes` under the change log's lock, a batch at a time, and the plain function `delivery_change_log_pending` that the tables' trigger functions call to record a change there: it inserts one pending row, notifies `delivery_changes` and answers the row's id as a `bigint`, taking no lock.
It widens `delivery_changes_kind_check` to the kinds `issue_facts` and `issue_filings`, and to the three eval kinds, whose triggers a later release adds, in two statements of its one transaction, which drop the check and add it again `not valid`, so no moment passes with the column unchecked.
Migrations `20261117100002_issue_facts_changes` and `20261117100019_issue_filings_changes` add the triggers `issue_facts_changed` and `issue_filings_changed`, which record each changed row as one pending change (`issue_facts`: the project, the issue and its close time before and after; `issue_filings`: the project, the filed issue and its filing time before and after), and record none for an update that moves only `updated_at`.
New tables and triggers on them, and a check constraint dropped and added again `not valid` on `delivery_changes`, which scans no row, so the migration holds `ACCESS EXCLUSIVE` on the table for the catalogue change alone: the previous release neither reads nor writes the new tables, writes only the kinds the old constraint admitted, and each census answers `0`.

Migration `20261127133240_delivery_changes_drain_at` replaces `delivery_changes_drain` so each moved row takes its `at` from the database clock under the change log's lock.
This keeps a delayed outbox row from aging out before a change with an earlier sequence.
The migration changes one function without reading or rewriting any stored row, so its census answers `0`.

Migration `20261128041128_issue_facts_plan_tuples` adds `issue_facts.plan_tuples` and `issue_facts.run_tuples`, each `bigint not null default 0`: the counts of the tuples of the issue's plans and of its runs that the row's computation read, which the Legion facts consumer compares with the counts now to find a plan or run write whose `dispatch_workflow_plans` or `dispatch_workflow_runs` notification it never heard (Background loops, above).
A column with a constant default is a catalogue change that rewrites no row, so the migration holds `ACCESS EXCLUSIVE` on `issue_facts` for its one `alter table` alone; a row it leaves at `0` is written again by the first whole read of each project under the new build, and its census answers `0`.

Migration `20261120222732_block_refs_to_source` creates `block_refs_to_source` on `block_refs (to_kind, to_id, ((artifact_id)::text))`, and `20261120222733_drop_block_refs_to` drops `0121`'s `block_refs_to` on `(to_kind, to_id)` behind it.
`heldByABlock`'s probe of `block_refs` (`refs/graph.go`) compares all three columns, and through `block_refs_to` it read every block link into the node once for each document that mentions it and filtered the source document: 999,000 rows removed for an issue that 1,000 documents mention in their text and in two blocks each.
The new index's first two columns are the old one's, so every read `block_refs_to` served it serves, and `block_refs` keeps one index of targets, with the key the target indexes of `comment_block_refs`, `message_block_refs` and `ask_block_refs` already have.
The build is a plain `create index` in the runner's transaction, not `concurrently`.
Under the `Recreate` rollout of the release it shipped in, production ran one app pod, which migrates before it listens, so no writer ran while the build held `SHARE` on `block_refs` for one scan of the table.
Production now runs two replicas under `strategy: RollingUpdate`, which overlaps the old and the new pods, so where a deployment applies this migration in a rolling update, the build holds off the old pods' writes to `block_refs` for that scan (below).
The census admits it only while `block_refs` is under `CensusTableLimit` and refuses it above, and then the build must be rewritten in the concurrent form (`-- pgmigrate:non-transactional`, `create index concurrently if not exists`, alone in its file) before the deployment can move.
The drop sets `lock_timeout` to `120s` for its own transaction, because it takes `ACCESS EXCLUSIVE` on `block_refs` for the instant it unlinks the index and waits for any read an earlier pod left running or still runs, which can outlast the runner's three attempts under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
That bound holds on each try, and `store.Migrate` tries a migration up to 3 times after a lock timeout (`pgmigrate.RetryLockTimeouts`), so the drop waits up to 120 s on each of those 3 tries.
Where two builds serve at once, the build holds off the earlier build's writes to `block_refs` for its scan, and the drop its reads and writes for as long as it waits, up to 120 s on each of `store.Migrate`'s 3 tries.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
The release before them reads `block_refs` by `to_kind` and `to_id` alone, which the new index serves, so it runs unchanged beside them.

Migration `20261101030537_server_processes_schema` adds four columns to `server_processes`:
`schema_version` and `schema_creatable`, the document schema numbers each process reads and creates, which the document socket's admission reads (Two builds at once, above);
`embedder_identity`, the identity of the process's embedder; and `file_store`, whether it stores files in a bucket.
Their defaults are constants (`0`, `0`, `''` and null), so Postgres rewrites no row, and a row at the defaults is a process of the release before it, which names its columns in every statement on the table and so neither reads nor writes these.
Nothing else is read, locked or rewritten, and its census answers `0`.

Migration `20261101030538_embedder_active` creates `embedder_active (one, identity, since)`, at most one row (`one` is the primary key and can only be true):
the embedder identity whose processes embed and drop vectors (Search, below).
It is a new table: nothing existing is read, locked or rewritten, the release before it neither reads nor writes it, and its census answers `0`.

Migration `20261101143203_outbox_claim` gives the outbox's batch read three partial indexes and drops the two the per-row claim read.
`events_outbox_fresh` on `(id)` holds the unpublished events never tried, `events_outbox_retry` on `(next_attempt_at, id)` those waiting on a back-off, and `events_outbox_owner` on `(coalesce(issue_key, artifact_id::text, project_key), id)` each owner's unpublished events;
none holds a published event or a pending subscription command, so the read walks past neither.
It adds `events.publish_error`, nullable text with no default, a catalog change that rewrites no row:
why an event's last attempt failed, cleared once it is published.
It drops `events_unpublished` (`0003`) and `events_unpublished_ready` (`0020`), which only the per-row claim read;
the release before it reads neither the new column nor the new indexes, and its claim still runs without the dropped ones, at a cost.
That claim's predicate, `coalesce(payload ->> 'pending', 'false') <> 'true'`, proves none of the three new indexes' `(payload ->> 'pending') is distinct from 'true'`, so the earlier release reads the whole of `events` in a sequential scan on every scan it makes:
on 1,000,000 event rows, the last 100 unpublished, on Postgres 17, 125 ms and every one of the table's 19,231 pages, where `events_unpublished` took 3.4 ms.
It pays that while it serves beside this release in a rolling update, which is one more reason to deploy this release with `strategy: Recreate` (below), and for as long as a rollback to it lasts.
The migration runs in one transaction, so every lock it takes is held until it commits.
It builds the three indexes first: each reads every row of `events` under `SHARE`, which holds writes to `events` from then until the commit and lets reads go on (no `concurrently`, which a migration's transaction cannot run):
1.1 s on 1,000,000 event rows and 7.2 s on 5,000,000, on Postgres 17 with two cores.
It then adds the column and drops the two old indexes, each under `ACCESS EXCLUSIVE`, which holds reads of `events` too, so reads wait only for those last statements, which rewrite no row, and for the commit.
Its census answers `0`, since it refuses and rewrites no row, and the census reports `events`, the table it locks, with its row count and size.

From `20261101143203`'s release on, `next_attempt_at` is only a back-off, and an unpublished event holds back its owner's later events from each destination it has not reached.
The rows that start doing so at the deploy are the unpublished events that are not pending commands;
count them by attempt before the deploy with `select attempt_count, count(*) from events where published_at is null and
(payload ->> 'pending') is distinct from 'true' group by attempt_count order by attempt_count`.
The release before it takes no publisher hold and still claims and publishes batches of its own, and this release reads those one-minute claims as back-offs alone, so while a rolling update runs both the two publish side by side:
an issue's events can arrive out of order, as they could between two processes of the earlier release, and one event can be sent by both, its second copy dropped by JetStream's MsgId or by its receiver's dedupe.
A deployment that wants neither, nor the earlier release's whole-table claim scans, replaces the running server rather than rolling it for this one release (`strategy: Recreate`).

Migration `20261116112354_events_refused_destinations` adds `events.refused_destinations`, nullable `jsonb` with no default, a catalog change that rewrites no row:
an object of subject to error text, with one entry for each destination that NATS refuses the same way however often it is sent (`bus.ErrRefused`) and whose stand-in NATS refused too.
The outbox writes each such subject there, merged with what the row holds, and never into `published_destinations` (`recordBatch` in `internal/dispatch/outbox/publisher.go`).
Its planner skips the subjects of both columns, so no retry sends a refused destination again (`publishBatch`).
An event whose other destinations are all reached is published, with no attempt counted.
The release before it neither reads nor writes the column and still records a refused destination in `published_destinations`, so the two roll side by side.
It refuses and rewrites no row; its census answers `0`.

Migration `20261101180039_comment_fallback_copies` creates `comment_fallback_copies`, the copies of a new comment the outbox held back for a mention it waits on no longer - one the delivery sweep resends, one a sender still holds queued behind a lane held past a claim lease, and one a Retry overtook while its sender holds it - one row per comment and destination topic, which the outbox's fallback pass publishes once that send fails and settles with nothing published once it lands, or once the author has deleted the comment (`publishFallbackCopies` and `fallbackCopyWithdrawn` in `internal/dispatch/outbox/mentions.go`), and its partial index of the unsettled rows.
It names no other table, so a plain `create table` and `create index` in the runner's transaction lock only the new table, and the release before it neither reads nor writes it, so that release runs over the new schema unchanged and the census answers `0`.
That release does not publish a `comment_fallback_copies` row either:
it has no fallback pass, and its outbox skips an event already published, so a copy a row holds is never sent once it serves alone.
Before rolling back past `20261101180039`, run `select count(*) from comment_fallback_copies where settled_at is null` and roll back only when it answers `0`, or let this build drain the rows first.

Migration `20261124134448_outbox_role_copy_expiries` creates `outbox_role_copy_expiries`, one row for each copy the outbox kept on a role's kept lane whose hour ended with no session taking it, as the listener's expiry notice names it (event, role, its stream sequence, its dedupe key, and when it was kept and dropped), keyed by event, role and `keep_attempt`, the outbox's own count of that pair's expiries (1 for the first), with the outbox's keep of the next attempt as the row's own outcome (`readKeptExpiries` and `keepExpiredCopiesAgain` in `internal/dispatch/outbox/role_expiry.go`), and its partial index of the unsettled rows; `outbox_kept_expiry_cursor`, the one row holding the stream sequence of the last notice the outbox read and the identity of the stream that sequence counts in, so a stream created again is read from its first notice; and `outbox_role_undelivered_notes`, one row for each event recorded undelivered to a role, grouped into one-hour windows per issue and role, each window's message posted on the issue once its hour ends (`postUndeliveredNotes` in `internal/dispatch/outbox/role_undelivered_notes.go`), with its two indexes.
It names no other table, so a plain `create table` and `create index` in the runner's transaction lock only the new tables, and the release before it neither reads nor writes them, so that release runs over the new schema unchanged and the census answers `0`.
That release reads no notice either: the notices the listeners store meanwhile wait in the stream, and the first process of this release reads them from the stream's first one on, so a notice stored while the earlier release served is acted on as long as the stream still holds it.
Before rolling back past `20261124134448`, run `select (select count(*) from outbox_role_copy_expiries where settled_at is null) + (select count(*) from outbox_role_undelivered_notes where posted_at is null)` and roll back only when it answers `0`, or let this build drain the rows first: the release before has no expiry pass, so a row left unsettled is an event that is neither kept again nor recorded undelivered, and a note left unposted is a message nobody posts.

Migration `20261101144855_block_pointer_links` gives `block_refs` a nullable `to_types text[]`, the types a typed block's `block[]` pointer may point at (null:
any), creates the function `block_ref_listed(to_types, to_id)`, true when `to_types` is null or no current `document_blocks` row of the target has a type outside it, and re-states `graph_edges` with `0142`'s arms, its `block_refs` arm listing a row only while `block_ref_listed` holds ("Reference graph" below states the typed block rules).
The column is added with no default, so no row is rewritten, and the previous release, which neither reads nor writes it, keeps writing rows that hold null and so are listed as before.
The column takes `block_refs` `ACCESS EXCLUSIVE` and the view `graph_edges` `ACCESS EXCLUSIVE` for the migration's short transaction, so a block index write and a reference read wait behind it.
It refuses and rewrites no row; its census answers `0`.
The shipped `plan_task` and `check` declare the `block[]` attributes `serves` and `needs`, so a document written since they shipped holds pointer rows, which a build that does not read `to_types` lists as it lists every other `block_refs` row.

Migration `20261101182419_ask_followers_session` creates `ask_followers_session_id` on `ask_followers (session_id)`, for the `followed_by` arm of `graph_edges`, which `refs.BacklinkCounts` now reads directly rather than leaving the planner the whole view.
The arm reads `ask_followers` by `session_id` and had no index for it:
the table's primary key leads with `ask_id`, which cannot serve that predicate, and its only other index, `ask_followers_ask_id_text` (`0032`), is on the ask as well, so every count of a session's backlinks scanned the table.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `ask_followers` while it builds:
the build waits out a write of a follower already open and holds off a new one for that moment, while reads are not held, and the table is small.
Its census answers `0`: one index on an existing column, refusing no row and rewriting none.

Migration `20261101182426_asks_issue_key` creates `asks_issue_key` on `asks (issue_key)`, for the read of every ask of one issue that `GET /api/v1/issues/{key}/asks` makes with no state filter (`api/asks.go` `listIssueAsksQueryAll`) and for the reference closure's read of an issue's asks.
No index served either: `asks_open` (`0001`) is partial on `state = 'open'`, which a read asking for every state cannot use, and every other index of `asks` is keyed on something else, so both scanned the table.
The read orders by `created_at, id` within the issue, so `(issue_key, created_at, id)` would be strictly better
— the index would answer the order too and leave the plan no sort
— and this migration keeps the plain key the spec names, because the sort is over one issue's asks and this release does not change the statement.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `asks` while it builds: ask writes wait, reads do not.
Its census answers `0`: one index on an existing column, refusing no row and rewriting none.

Migration `20261101182433_messages_issue_roots` creates `messages_issue_roots` on `messages (issue_key, created_at, id)`, for the read of an issue's root messages that `GET /api/v1/issues/{key}/messages` makes, `where issue_key = $1 and in_reply_to is null order by created_at, id` (`api/messages.go` `listIssueRootMessagesQuery`).
No index of `messages` led with `issue_key` — `messages_in_reply_to` (`0033`) leads with the parent and `messages_search` (`0061`) is the text index
— so every read of an issue's threads scanned the table, 15.8 s of database time in the 24 hours to 2026-10-30 22:00Z.
The key is the read's predicate and then its order, so the plan takes one range of the index and sorts nothing.
It is deliberately not partial on `in_reply_to is null`:
the reference closure reads an issue's messages whatever they reply to, and one whole index serves both reads.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `messages` while it builds:
message writes wait, reads do not, and the census of 2026-10-30 gives `messages` 5,810 rows and 20 MiB.
Its census answers `0`.

Migration `20261101182440_drop_asks_open_artifact` drops `asks_open_artifact`, `asks (artifact_id) where state = 'open' and artifact_id is not null` (`0009`).
It was built for the one read that lists a document's open asks (`api/asks.go` `listArtifactAsksQueryOpen`), and that read uses `asks_artifact_id` (`0032`) instead, which a plan test holds it to;
the index audit of 2026-10-25 found `asks_open_artifact` unused from 2026-10-16 to 2026-10-25.
An index nothing reads is write cost on every ask that opens, closes or changes its document, and one more plan for the planner to cost on every read of `asks`.
The drop is a contracting change, and the expand-then-contract rule does not hold it to the next release:
an index is not a shape the running code reads, so the release before this one and the release after it both keep working over this schema, with one plan choice fewer.
`drop index` takes `ACCESS EXCLUSIVE` on `asks` for the instant it unlinks the index, inside the runner's transaction, so every read and write of an ask waits behind it for that moment.
Its census answers `0`: the drop reads no row, refuses none and rewrites none, and the census report still names `asks`, the table behind the index, so a deployment sees what it locks.
No operator follow-up: nothing is left to rebuild, and a rollback past it is an image rollback alone, since no release reads the index.

Migration `20261101182447_document_search` creates `document_search`, one row for each document holding its latest version's `search` vector (`artifact_id`, `number`, `created_at`, `search`), and `document_search_vector`, the GIN index over that vector.
Search's document arm, the related-item check's and the related-terms probe's each read every document's latest version through a lateral join and tested `v.search @@ q.tsq` on it before this release, because `artifact_versions.search` has no index and can have none:
`0010` left it out, since an index over every version would also find a word only an old version holds, and `artifact_versions` is 5.2 GiB, above the size the pre-deploy census lets a migration touch.
One row per document is an index over exactly the versions search reads.
The table declares no foreign key to `artifacts` or to `artifact_versions`:
a `references` makes the census size the table it points at, and when this migration was written the census did not admit a `create table`, so a key to `artifact_versions` would have refused every deploy carrying this migration.
Today the census still sizes the table a `references` points at, and it holds that table to the limit unless the migration is exempt ("Pre-deploy census" below), which needs the census to admit every statement of the migration.
Nothing is lost by leaving it out, because every reader joins `artifacts` on `a.kind = 'doc'`, so a row whose document no longer exists cannot surface;
there is no delete path and no trigger for one, since no production code path deletes an artifact or a version.
Both statements lock only the table this same migration creates, which no other session can reach before the commit, so the transaction holds nothing of `artifacts` or `artifact_versions` and takes milliseconds.
Its census answers `0`: the table is new and holds no row, and the migration reads no other table.
No operator follow-up — `20261101182454` keeps the table in step and the boot's fill (`20261101182501` below) covers the documents already stored, both in the same boot.

Migration `20261101182454_artifact_versions_document_search_trigger` creates `artifact_versions_document_search`, the function and the `after insert or update of markdown, search` trigger on `artifact_versions` that writes each version into `20261101182447`'s table under `on conflict (artifact_id) do update … where excluded.number >= document_search.number`, so a late write of an older version and an edit of an old version both leave the latest version's vector in place.
It fires after `0058`'s BEFORE trigger has filled `search`, and `when (new.markdown is not null)` keeps a version with no markdown
— an image or a file upload, whose vector is null — from blanking the document's row, exactly as `0122`'s trigger guards itself.
`update of search` is in the column list so that a writer setting the vector directly cannot leave the table behind.
A function and a trigger are the migration's only two statements, which is what exempts it from the census's table-size limit (`internal/pgmigrate/exempt.go`):
neither reads a row, so the time they hold their lock does not grow with the table.
Its census answers `0`: a trigger runs only on later writes and rewrites no row already stored.

The risk `20261101182454` carries is its lock.
`create trigger` takes `SHARE ROW EXCLUSIVE` on `artifact_versions`, the 5.2 GiB table every document save writes and every search page still reads for its snippet:
a read is not held, since `ACCESS SHARE` does not conflict with it, but every version write waits for the commit, and the migration waits for every version write already in flight.
Every migration runs with `lock_timeout` at [`pgmigrate.LockTimeout`](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), and the runner applies one whose lock wait outlasts it `pgmigrate.LockTimeoutAttempts` times, three, pausing with doubling pauses (two seconds then four seconds) between attempts and holding nothing meanwhile.
A holder that outlives all three fails the migration and the boot with it:
that pod never serves, the release before it keeps serving every request, and the deployment reports the new pod crash-looping.
A retry is safe — the failed attempt's transaction rolled back, so nothing of it is in the database and no version record was written, and the next boot applies the migration again from the same state.

Migration `20261101182501_document_search_backfill` creates `document_search_backfill`, the one row that records how far the fill of `20261101182447`'s table has got:
the keyset cursor (`artifact_id`, the highest document the pass has covered, the all-zero uuid before its first batch) and `done`.
It writes no `document_search` row and reads no large table, so it locks only the table it creates and commits in milliseconds.
Its census answers `0`: a new table, whose one row the migration inserts.

The fill itself is `store.FillDocumentSearch`, which the boot runs immediately after the migrations and before the server serves (`cmd/dispatch/main.go`), not a migration.
A migration is one transaction, and the single statement this used to be
— `insert … select distinct on (artifact_id) … from artifact_versions where markdown is not null order by artifact_id, number desc` — measured 35.5 s on a production-shaped database (`artifact_versions` 3337 MB, 200,000 versions, 40,000 documents), with every row it wrote uncommitted for those 35.5 s.
`20261101182454`'s trigger is live by then, so a version write to a document the statement had already written ran its own `insert … on conflict (artifact_id) do update` on that key and waited for the whole statement;
that writer holds its issue's owner lock (`store.LockOwner`) and its document's room for the whole wait, every other write on that issue queues behind it, and an API writer sets no `lock_timeout`.
Each batch is instead one short transaction that takes the next `store.DocumentSearchFillBatch` documents by keyset above the cursor, writes their latest versions under the same write guard as `20261101182454`'s trigger (`on conflict (artifact_id) do update … where excluded.number >= document_search.number`, so a row the trigger wrote while the pass runs is never replaced by an older one), moves the cursor and commits.
The batch is 1,000 documents, about 0.9 ms a document on the shape above, so a batch is about a second and the pass about forty of them, and a writer that meets a key the pass holds waits for one batch rather than for the whole fill.
The cursor is taken from the ids the batch read and never from the insert's `returning`, because a row the guard skips returns nothing and the cursor would stall on it;
the pass is finished when a batch takes no further id, and each batch is idempotent, so running it twice, or from two processes at once, writes the same table.
A boot after the pass has finished reads that one row and stops, so it costs no read of `artifact_versions` at all.
A failure stops the boot (`slog.Error`, then exit 1), unlike the `asks_anchor_artifact_id` count beside it:
this release's search reads `document_search` alone, so a process serving with the table unfilled would answer a search with documents missing.
The rolling deploy keeps that correct — the release before this one serves every request until the new process has filled the table and begins serving
— and the operator follow-up is that wait:
a pod of this release takes the fill's time (about 35 s on production's shape) to become ready on the first boot after the deploy, and the boot logs each batch and the total.

Migration `20261117100008_session_titles` creates `session_titles`, one row for each session that ever stamped a title: `session_id`, the primary key; `title`, the title its newest titled event stamped, which a check holds to a non-empty string; and `titled_at`, that event's `created_at`.
`delivery.ResolveSessionTitles` reads it by primary key, one `session_id = any($1)` read of `session_titles_pkey` for a page's whole list, where it read `events` on every page read: the `distinct on` read before #3517 cost 42 to 133 ms of a Delivery answer over three projects and 812,386 events, and #3517's ordered read a session of `events_session_actor_created_at_idx` still read `events` each time.
A session with no row is named by its id, as one with no titled event was.
The table is new and declares no foreign key, so the migration locks only it and commits in milliseconds; the release before it neither reads nor writes it, and its census answers `0`.

Migration `20261117100010_issues_unowned_p0` builds `issues_open_p0` on `issues (project_key) where priority = 0 and status <> 'done'`, the open issues whose own priority is 0 (161 rows in production on 2026-11-23, of 13,279 issues).
No index of `issues` held `priority` before it, so a read of the open P0 issues scanned every issue of every project.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), because every issue write, claim, route and status change writes `issues`:
a concurrent build takes `SHARE UPDATE EXCLUSIVE`, which no read or write of an issue waits for.
A failed build leaves an INVALID index of that name on `issues`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot.
Its census answers `0`: an ordinary index refuses and rewrites no row.

Migration `20261127112234_issues_done_p0` builds `issues_done_p0` on `issues (key) where priority = 0 and status = 'done'`, the done issues whose own priority is 0, `concurrently` and recovered from a failed build as `20261117100010` is.
Its census answers `0` (`select 0;`) for the same reason: an ordinary, non-unique index refuses and rewrites no row, where a count of the rows it will hold, hundreds of done issues with an own P0 in production, is a census the deploy would refuse to apply.
An issue with no priority of its own takes the priority of the nearest issue above it that has one, at any status and in any project, within `refs.IssueDepthCap` links (dispatch://INFRA-5793), so the open P0 issues are the issues not done whose resolved priority is 0, and a done P0 passes P0 to an open child.
`delivery.ListUnownedP0`, `delivery.CountUnownedP0` and `delivery.OpenP0Keys`, the live hub's set of open P0 keys, read them by one descent (`openP0Descent` in `internal/dispatch/delivery/unowned.go`): from every issue whose own priority is 0, the open ones through `issues_open_p0` and the done ones through `issues_done_p0`, each read repeating its index's predicate so the planner reads the whole of each and no other row of `issues` for them, then through `issues_parent_key` to the children whose own priority is null, their children whose own priority is null, and so on, at most `refs.IssueDepthCap` links, keeping what is not done and, for the unowned reads, has no claim and no route.
A read of one project starts from every project's P0 issues too, since an issue of the project can take P0 from an issue of another, and keeps that project's issues of what the descent reaches.
The live hub reads `OpenP0Keys` as it takes its event feed and in each recompute of a timeline or measures view, and between those reads applies the `resolved_priority` of each `issue.created`, `issue.updated` and `issue.closed` payload, the quiet ones included (`api/delivery_live_hub_intake.go`, `applyEventLocked`).

Migration `20261117100015_events_session_titles` creates `events_session_title`, the function and the constraint trigger `after insert on events`, `deferrable initially deferred`, that writes each titled event of a session actor into `20261117100008`'s table under `on conflict (session_id) do update … where excluded.titled_at > session_titles.titled_at`.
So the newest titled event keeps the title, and an event that carries no title takes none away.
Every event of one transaction has the transaction's start as its `created_at`, and of two titled events of one session in one transaction the one inserted first keeps the title, which is the order the read it replaces took.
Two transactions of one session that start in the same microsecond also give their events one `created_at`: the one that commits first keeps the title, where the read it replaces could name the other, and a later titled event of the session replaces either.
The row is written in the event's own transaction, at its commit: a reader sees the new title exactly when it sees the event, and the title row is locked after every lock the transaction's statements took.
It is a trigger rather than a write in `events.Broker.Append` because a process of an earlier release over this schema, and every test that seeds events with a bare insert, write events without that code.
A function and a trigger are the migration's only two statements, which exempts it from the census's table-size limit (`internal/pgmigrate/exempt.go`): neither reads a row of `events`.
`create trigger` takes `SHARE ROW EXCLUSIVE` on `events`, which waits for every transaction that has inserted an event and holds new inserts back while it waits, under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`) a try.
Its census answers `0`: a trigger runs only on later inserts and rewrites no row already stored.

Migration `20261117100016_session_titles_backfill` creates `session_titles_backfill`, the one row that stands for the fill of `20261117100008`'s table for the events stored before `20261117100015`'s trigger: `session_id`, the keyset cursor, `''` before the first batch.
It writes no `session_titles` row and reads no other table, so it locks only the table it creates; its census answers `0`.
The fill is `store.FillSessionTitles`, which the boot runs after `store.FillDocumentSearch` and before the server listens (`cmd/dispatch/main.go`), not a migration, for `20261101182501`'s reason: one statement would read every session's events in one transaction while the trigger is live, and a write of a session the statement had already written would wait for the whole statement at its commit.
Production runs two replicas under `strategy: RollingUpdate`.
A new pod listens only after the migrations and the fill, so the old pods serve requests while the migrations and the fill run.
The old build reads titles from `events`, and `20261117100015`'s trigger stores the titles of the events the old pods write.
A failed fill exits the new pod, stops the rollout and leaves the old pods serving.
Each batch is one short transaction that takes the next `store.SessionTitlesFillBatch` (1,000) sessions above the cursor, writes each one's newest title under the trigger's own guard, so a row the trigger wrote meanwhile is never replaced by an older one, moves the cursor and commits.
The batch that takes no further session deletes the row, so a boot after the pass has finished reads one empty table and stops, and a database emptied of its rows owes no fill.
A failure stops the boot (`slog.Error`, then exit 1): this release reads titles from `session_titles` alone, so a process serving with the table unfilled would name every earlier session by its id.
The operator follow-up is the wait for the migrations and the fill on the first boot of this release:
`packages/envoy/scripts/session-titles-scale.sh` times the four migrations and the fill together on 1.5 million titled session events, more than 1.25 times production's newest event id on 2026-11-24, and they end inside the 60 s that leaves the compose deployer's 90 s room for the rest of the boot.

Migration `20261126203311_delivery_run_jobs_failed` builds `delivery_run_jobs_failed` on `delivery_run_jobs (repo, run_id) where conclusion = 'failure'`, the failed jobs alone.
The Delivery reads of a deploy run's jobs name the jobs they read (`delivery.ListRunJobsForRuns`, `name = any($3)`, a descent of the primary key for each run and name), where the read with no name read every job of each run, 660 ms a call at ten times the stated run rate.
The timeline lists each deploy run with its failed jobs and the job that failed first, which can be any job the run holds, so it reads each run's production jobs by name and its failed jobs through this index (`delivery.listRunJobsFailedForRuns`), whose read grows with the runs' failures and not with every job they ran.
The predicate is the read's own `conclusion = 'failure'`, written into its statement rather than bound, so the planner proves the index under a generic plan too.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), because the intake and the reconcile write `delivery_run_jobs` on every job listing: a concurrent build takes `SHARE UPDATE EXCLUSIVE`, which no read or write of a job waits for.
A failed build leaves an INVALID index of that name, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot.
Its census answers `0`: an ordinary index refuses and rewrites no row.

Migration `20261117100023_delivery_run_jobs_named` builds `delivery_run_jobs_named` on `delivery_run_jobs (repo, name, run_id)` with `include (started_at, completed_at, conclusion, apply_step, apply_step_conclusion)`.
`delivery.ListRunJobsForRuns` reads deploy jobs by name through this index in an index-only scan, which skips heap pages that the visibility map marks all-visible.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), so ordinary reads and writes of jobs can continue.
If a failed build leaves an INVALID index of that name on `delivery_run_jobs`, the runner drops it with `DROP INDEX CONCURRENTLY` before it builds the index again on the next attempt or boot.
Its census answers `0`: this non-unique index refuses and rewrites no row.

Migration `20261101182508_search_term_queue` creates `search_term_queue`, the items whose search text has changed since each project's word counts were last written.
The related-terms refresh counted every issue, document, comment, ask and message of every project every ten minutes, 1,882 s of database time in the 24 hours to 2026-10-30;
with this table it applies what changed and counts a project again only where no pass of this build has counted it.
Each row names the kind of item, the item
— a comment, an ask and a message by their own id, an issue by its key, a document by its artifact
— and the issue or the artifact whose project it takes, all copied from the row the trigger was handed, so a pass finds the project of an item that has since been deleted.
It carries the vector the item held before the change, which is what a pass subtracts, and the `pg_current_xact_id()` of the transaction that wrote it, which is what tells a change a pass's own snapshot sees from one committed after it.
The table declares no foreign key, to any table:
a `references` makes the census size the table it points at, and when this migration was written the census did not admit a `create table`, so it would have held that table to the size limit.
A key to an item would also refuse the very row a delete queues.
Today the census still sizes the table a `references` points at, and it holds that table to the limit unless the migration is exempt ("Pre-deploy census" below), which needs the census to admit every statement of the migration.
Both statements lock only the table this migration creates, which no other session can reach before the commit, so it takes milliseconds.
Its census answers `0`: the table is new and the migration reads no other.
No operator follow-up — the queue starts empty, and the first pass of this release counts every project in full, so nothing is owed for the writes made before it.

Migration `20261101182515_search_term_totals_snapshot` adds `snapshot pg_snapshot` and `snapshot_at timestamptz` to `search_term_totals`, both nullable and with no default.
Every pass of this release writes `items`, `refreshed_at`, `snapshot` and `snapshot_at` in the one statement that counts, `refreshed_at` and `snapshot_at` from that statement's `statement_timestamp()` and `snapshot` from the `pg_current_snapshot()` it takes there, and then drops exactly the queue rows that snapshot sees.
A later pass applies the queue on top of those counts only where the row is its own work, which is `snapshot is not null and refreshed_at is not distinct from snapshot_at`; otherwise it counts the project again.
The signal is that comparison and not a null snapshot, because the release before this one updates `items` and `refreshed_at` alone and leaves this release's snapshot in place, so during a roll a rule keyed on a null snapshot would apply the queue on top of counts that rebuild already held.
Adding a nullable column with no default writes `pg_attribute` and rewrites no row;
the `ACCESS EXCLUSIVE` it takes on `search_term_totals`, one row per project, is held for that catalog write alone.
Its census answers `0`: it reads no row, rewrites none and refuses none, and every row already there reads as the null snapshot of a project this release has not counted yet.
No operator follow-up.

Migration `20261101182522_search_term_queue_triggers` creates the five functions and the five triggers that fill `20261101182508`'s queue:
`asks` on `insert or delete or update of question, options, answer, search`, `comments` on `body, search`, `issues` on `key, title, search`, `messages` on `body, search` — the columns each item's search vector is built from (`0057`–`0061`) and the vector itself, since a write that sets `search` directly is a change to what the project holds and nothing else would see it
— and `document_search` on `insert or update of search`, which is where a document's change is taken from, because `20261101182447`'s table already holds exactly the vector the refresh counts and `20261101182454`'s trigger writes it inside the `artifact_versions` write.
The event broker advances `issues.last_seq` and `artifacts.last_seq` on every event and neither column is in a list here, so an event append queues nothing.
Each trigger is one insert that reads no row, which is what holds the writes to the 10% this change allows them.
Eleven statements, a `set` and then each a `create function` or a `create trigger`, which is what exempts the migration from the census's table-size limit (`internal/pgmigrate/exempt.go`):
the exemption is per migration and not per table, so one migration carries all five where five would have taken five lock windows and four more migrations.
`create trigger` takes `SHARE ROW EXCLUSIVE` on its table
— reads are not held, writes wait for the commit
— and the five are taken in one fixed order, `asks`, `comments`, `issues`, `messages`, then `document_search`, so two migrations written to this rule cannot each hold a lock the other waits for.
The four item tables are small (the census of 2026-10-30 gives `comments` 110 MiB and `messages` 20 MiB), and the functions, which lock no table, are created first, so the lock window is the five `create trigger` statements alone.
The migration still holds each table's lock while it waits for the next, and a live writer that writes two of these tables in the other order closes a cycle with it:
a comment write that goes on to write `asks`, as for `0066`, or a version write, whose insert takes `document_search` through `20261101182454`'s trigger and whose task-progress update then takes `issues`.
So it sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout` (1 s by default), as `0066` does:
it gives up first (`55P03`, nothing applied), the writer finishes, and the runner applies it again, `pgmigrate.LockTimeoutAttempts` times, three, with doubling pauses (two seconds then four seconds), then at the next boot.
The cost is `0066`'s too: a holder that outlasts half a second on every attempt fails that boot, and so does an autovacuum of `asks`, `comments`, `issues`, `messages` or `document_search` that Postgres does not cancel for the runner's first lock, as for `0066`;
the release before keeps serving, and a retry is safe because the failed attempt's transaction rolled back.
Its census answers `0`: a trigger runs only on later writes and rewrites no row already stored.
The operator follow-up is the queue itself:
each row carries a copy of an item's old vector, a 660 KB document's included, so if the refresh loop stops, `select count(*) from search_term_queue` grows, and the recovery is a full build, which the refresh already runs for a project whose snapshot is null.

Migration `20261101183525_graph_edges_ask_parts_and_block_pointers` re-states `graph_edges` once with the arms of both migrations of this release that wrote it.
`20261101143211` added an ask's parts and `20261101144855` filtered the `block_refs` arm by `block_ref_listed`, each from `0142`'s arms, and timestamps sort them, so the later one replaced the view the earlier one wrote.
This states every arm of both, and is the arm list a later migration re-states from.
It creates nothing and reads no stored row; it refuses and rewrites no row, and its census answers `0`.
It takes the view `ACCESS EXCLUSIVE` for its short transaction, as the two before it do.

Migration `20261103205037_refs_grammar_owed` creates `refs_grammar_owed (kind, id, enqueued_at)`, the queue of text owed an index with the whole reference grammar
— the bare issue keys, the `#id`s naming a document's question blocks and the short ids a text writes — which a build that predates them indexes without.
`kind` is `comment`, `ask`, `message`, `artifact` (a document at its latest version) or `scope`, whose id is a document whose question blocks moved and which owes a re-index of every source whose text belongs to it (`refs.ScopeSources`), and `refs_grammar_owed_enqueued` is the index the drain reads oldest first.
It is a queue of its own rather than a row in `0121`'s `block_grammar_owed` because a server of the previous release drains that table:
during a rolling update it would consume the rows seeded there, index that text with the grammar it knows and delete them, and this release would never re-index them.
It also creates the three trigger functions no trigger calls until the four migrations after it (`refs_grammar_owe`, whose kind is its trigger's argument, `refs_grammar_owe_version` and `refs_grammar_owe_ask_scope`).
It creates a table, an index and three functions and touches no row, and the release before it neither reads nor writes any of them; its census answers `0`.

Migrations `20261103205038_comments_refs_grammar_trigger`, `20261103205039_asks_refs_grammar_trigger`, `20261103205040_messages_refs_grammar_trigger` and `20261103205041_artifact_versions_refs_grammar_trigger` attach those functions, each in its own migration so each transaction holds one table's `SHARE ROW EXCLUSIVE` alone (`0122`-`0125`'s precedent), so a write of that table waits behind it while a read does not.
They enqueue whatever the text says: no cheap SQL predicate finds a bare issue key, a `#id` or a short id, where `0123`-`0125` could test `like '%#b-%'`, and `0122`'s document trigger is the precedent for a trigger that enqueues every write.
What they test is whether the write changed what the index reads
— the text, and the columns that say which document a `#id` in it resolves against (`refs.ScopeOf`)
— since a write that leaves every one of them as it found it cites exactly what it cited.
A comment is owed on insert and on an update that changes `body`, `reply_to`, `artifact_id`, `ask_id`, `issue_key` or the `artifact_id` of its `anchor`, and an ask on insert and on an update that changes `question`, `block_artifact_id`, `artifact_id`, `issue_key` or the `artifact_id` of its `anchor`;
an issue message is owed on insert and on an update of `body`, and a direct message, which no mention is indexed from, is owed nothing.
Each of the two tables carries two triggers for this, one for the insert and one for the update, because a `WHEN` clause of an insert trigger may not name `OLD`.
The rest of an anchor is left out on purpose:
a settlement rewrites `anchor.quote` and `anchor.orphaned` as a quote moves (`docs/marks.go`) and writes `anchor.block_id` (`docs/anchor_blocks.go`) without re-indexing anything, so a trigger on the whole column would leave a row owed, and the drain re-reading an unchanged text, on every settlement that moves a quote.
An ask's `block_id` is left out for the same reason it is named by the scope triggers below:
it keys the question map of the document the block is on (`refs.QuestionMap`) rather than the ask's own scope, so a change to it owes that document's whole scope, which re-indexes the ask with every other source of it.
A markdown version owes its document and that document's scope, since the version declares the question blocks every `#id` in its scope resolves against, and an image's or file's version owes neither.
An ask that gains or changes `block_id` or `block_artifact_id` is the settlement of a question block, so it owes that document's scope, and the document it left as well where its block moved.
A write this release makes settles its own row in the write's transaction (`refs.replaceRefs`), so only a write of an earlier build is left owed.
Each touches no row; each census answers `0`.

Migration `20261103205042_refs_grammar_seed` owes that index to every text already stored:
each comment, each ask, each issue message and each document with a markdown version, and each such document's scope.
Those triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks`, `messages`, `artifacts` and `artifact_versions` and writes only `refs_grammar_owed`.
A write of a text already stored still waits until it commits, since that write's trigger meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two stored sources in the reverse of the seed's order can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `20261103205037`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.
The server drains them itself, a fourth batch of `docs.Service.RunBlockIndexReconciliation`, so the links and the edges of text stored before this release appear with no edit and no command run.

Migration `20261117025900_refs_forms_owed` creates `refs_forms_owed (kind, id, enqueued_at)`, the queue of text owed an index with the reference forms this release adds
— an issue's tab addresses (`dispatch://CORE-45/plan`, `/verification`, `/activity`, `/children`, `/artifacts`, `/collaborators`, `/conversation`, `/log`, and the same as dashboard URLs) and a document's dashboard URLs (`https://<origin>/issues/CORE-50/artifact/notes-md`, with `?v=` and `#b-`) — which a build that predates them reads none of, so its re-index of a text deletes the refs rows they wrote.
`kind` is `comment`, `ask`, `message` or `artifact` (a document at its latest version), with no `scope`, since these forms change no `#id`, and `refs_forms_owed_enqueued` is the index the drain reads oldest first.
A row stays owed until a build that reads these forms has indexed that text itself.
It is a queue of its own rather than a row of `refs_grammar_owed`, for three reasons:
a server of the previous release drains that table and settles a row by `(kind, id)` alone, so it would consume these rows with the grammar it knows;
this release drains that table inside the block-index pass, under `block-index`, a lease whose period one process serves for all, so a period an older process served would drain nothing of this step;
and that drain settles a document's row by owing it a block index, which any build's block-index pass may then write with the grammar it knows.
It also creates the two trigger functions the four migrations after it attach (`refs_forms_owe`, whose kind is its trigger's argument, and `refs_forms_owe_version`).
It creates a table, an index and two functions and touches no row, and the release before it neither reads nor writes any of them; its census answers `0`.

Migrations `20261117025901_comments_refs_forms_trigger`, `20261117025902_asks_refs_forms_trigger`, `20261117025903_messages_refs_forms_trigger` and `20261117025904_artifact_versions_refs_forms_trigger` attach those functions on the writes `20261103205038`-`20261103205041` owe `refs_grammar_owed` for, with the same predicates, each in its own migration so each transaction holds one table's `SHARE ROW EXCLUSIVE` alone:
a build that predates these forms re-reads the whole text on each such write, which deletes their rows.
The asks trigger also owes every write of an ask's `options` and of its `answer`, which `20261103205039` does not watch:
they are the ask's other parts, which such a build re-indexes on that write, its answer's one row write (`update asks set state = 'answered', answer = …`) included.
The asks' scope triggers have no counterpart here.
A write this release makes settles its own row in the write's transaction once it has indexed the source's whole text (`refs.Replacement.SettlingForms` and `refs.ItemIndexing.SettlingForms`, each riding in a statement of the write's batch), so only a write of an earlier build is left owed.
Each touches no row; each census answers `0`.

Migration `20261117025905_refs_forms_seed` owes that index to every text already stored: each comment, each ask, each issue message and each document with a markdown version.
Those triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks`, `messages`, `artifacts` and `artifact_versions` and writes only `refs_forms_owed`.
A write of a text already stored still waits until the seed commits, since its trigger's insert meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two stored sources in the reverse of the seed's order (comments, asks, messages, documents) can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `20261117025900`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `20261117025906_refs_forms_delete_trigger` owes `refs_forms_owed` every source whose edges a delete from `refs` removes, through one statement trigger over the deleted rows (`refs_forms_owe_deleted`), which owes each source of the statement once and keeps a row already owed as it stands.
An older build re-indexes text without writing its source row
— its drain of a `refs_grammar_owed` `scope` row, and its block-index pass of a document left owed one —
and no source trigger sees that, while its delete drops the edges of these forms all the same.
Only the four source kinds are owed, and only a `from_id` in the canonical lowercase spelling a source's `id::text` writes; a synthetic source's id owes nothing and is passed over rather than refused.
It holds `refs`' lock alone for its short transaction and touches no row; its census answers `0`.

Migrations `20261117025907_block_refs_refs_forms_delete_trigger`, `20261117025908_comment_block_refs_refs_forms_delete_trigger`, `20261117025909_message_block_refs_refs_forms_delete_trigger` and `20261117025910_ask_block_refs_refs_forms_delete_trigger` owe the same on a delete from each block table, through a statement trigger of the same shape on each:
`block_refs` owes its document, `comment_block_refs` its comment, `message_block_refs` its issue message and `ask_block_refs` its ask.
Such a build's re-index drops the edges a block holds with a delete of its own, which deletes no `refs` row where the text names the target elsewhere too
— a bare `CORE-1` in one block and `dispatch://CORE-1/plan` in another keep the refs edge, which the bare key still finds, while the second block loses its own —
and its re-index of an ask's parts on a resolution writes no column the asks trigger watches.
A delete that cascades from the owner's own delete owes nothing: the owner is gone, and owes no text.
Each holds its table's lock alone for its short transaction and touches no row; each census answers `0`.

This release settles a source's row only in a transaction that indexed the source's whole text, its blocks too, after every delete that index made:
`refs.replaceRefs` after the block index the same write made before it, an ask's parts index after its question (`refs.PlanAskParts` queued with `ItemIndexing.SettlingForms`, and the question reconciled after the parts on a write that holds the parts alone, as an answer, a resolution and the block index of an owed ask do), a gone source's re-index and `refs.ForgetDocument` after their delete, and `rebuild-refs`' orphan sweep, which deletes the edges of every gone source and then what the queue holds for every gone source, in one transaction.
A write that leaves the source's blocks for later settles nothing of this queue: `rebuild-refs`' re-index of each source, and a document version with no rendering, leave the source owed until this release's own block index of it, which a process of the previous release may otherwise take and write without these forms.
So only a delete by a build that does not settle the queue, or a write of this release that left the blocks to its block index, leaves a source owed.
The server drains the queue itself, in a duty of its own (`docs.Service.RunRefsFormsReconciliation`, lease `refs-forms`, `packages/envoy/AGENTS.md`), so the edges of these forms in text stored before this release, or rewritten by the release before it, appear with no edit and no command run.

Migration `20261102110000_artifact_document_roles` gives `artifacts` a nullable `role`, `verification` for the document an issue holds as `verification.md` and `plan` for its `plan.md`, null for every other document.
The upload route sets it from the slug when it creates the row and never changes it, as `is_primary` never changes, and the Verification and Plan tabs find their document by it rather than by reading names back.
Two checks hold it to those two values and to a markdown document of an issue, and the partial unique index `artifacts_issue_role` holds an issue to one document per role.
The backfill gives the role to the issue documents already stored under those slugs, so the Plan tab works on a plan written before this deploy;
`artifacts_ref_key_key` (`0009`) makes `<issue key>/<slug>` unique, so no issue holds two of either.
The column is nullable with no default, so the previous release keeps writing documents with no role, and the add and the backfill take `artifacts` `ACCESS EXCLUSIVE` in the migration's transaction.
It refuses and rewrites no row; its census answers `0`.

Migration `20261102110100_asks_approval_documents` lets one approval request name more than one document:
a spec and its issue's Verification document are approved in one Inbox card, and the human's answer records a review on each.
`asks.approval` grows a `documents` array, one entry per document with its `artifact_id`, `name`, `version` and `requested_version`, whose first entry is the document the request was opened on;
`approval.artifact_id`, `name`, `version` and `requested_version` go on holding that first document's four values, so the previous release reads such a request as the one-document request it has always read.
The backfill writes the array every stored approval already implies, and the trigger `asks_normalize_approval_documents` writes it for a row the previous release inserts or rewrites during a rolling deploy;
the rebuilt `asks_approval_kind_check` then requires the array, each entry held to the bounds the top-level four have always been held to.
`asks_open_approvals` (`0014`) still indexes the first document alone, and the new `asks_open_approval_documents` indexes every document of an open request, so a read by any of them seeks.
Every statement locks `asks` alone, the index build taking `SHARE`, so an ask write waits for it;
it refuses no stored row and rewrites only the approval blobs it fills in, and its census answers `0`.

Migration `20261102110200_artifact_review_kinds` gives `artifact_reviews` a not-null `kind` defaulted `person`, the other value being `plan_review`:
the approval a plan review records of a plan version (`POST /api/v1/artifacts/{id}/plan-reviews`), which no human is ever asked to give.
A plan review's state is `approved`, so `0120`'s trigger gives its row a sequence as it gives every other review one, and the approval goes stale at a later version exactly as a spec's does.
The constant default rewrites no row, so the statement holds `artifact_reviews` `ACCESS EXCLUSIVE` for the catalog change alone; its census answers `0`.

Migration `20261102122200_check_results` creates `check_results`, one row per result recorded against a `check` block of an issue's Verification document (`dispatch result`).
A row names the issue the result was recorded on, the check's own issue, document, block id, that block's `changed_version` and `text_sha256` when the result was recorded, the `role` (the role its session held on the recording issue, and `""` for none, as `POST /api/v1/issues/{key}/results` (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)) stores it since migration `20261128161114_check_results_no_role`; a row recorded before that keeps the role its request named), the `surface`, `run`, `observed`, `commit_sha`, `negative_control`, the `failed`, `skipped` and `excluded` counts, the `verdict`, the `screenshots`, the session and actor, and the `event_seq` of the `result.recorded` event on the check's issue.
The stored digest and changed version are what say the check's words moved after a result was recorded: a read compares them with the block's digest and changed version now, and the words moved where both differ.
Nothing updates a row — another run is another row — and a table check refuses a `pass` that counts a failed, skipped or excluded case.
`check_results_check` serves the Verification tab's read of one check's results newest first, and `check_results_issue` an issue's own reads.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261116094741_spec_check_results` creates `spec_check_results`, one row per result a CI job wrote for a check of the spec files at the commit it tested (`POST /api/v1/projects/{key}/results`).
A row names the project, the repository, the check, the commit, the check's procedure digest, the job and the leg read from the run's check run, the check run, the workflow run and its attempt, the verdict (`pass`, `fail` or `could_not_run`), the in-toto statement the read answers, the session of the token (`dispatch:ci-results-read` on a result Dispatch's own read of the run wrote, `20261201131239` below) and `recorded_at`, and `seq`, Dispatch's record order, which the read orders by.
Nothing updates or deletes a row: another run, attempt or leg is another row, and the table has no foreign key, so no delete of another table removes one.
`spec_check_results_commit` on `(project_key, commit_sha, check_id)` serves the read of one project's results at one commit.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261201131239_spec_check_run_reads` creates `spec_check_run_reads`, one row for each attempt of a CI-results run Dispatch read with its own GitHub App to record the results of the checks of the spec files its job's report holds.
A row names the run's repository (`owner/name` in lower case), the run and its attempt, which are its primary key, the project whose default repository the run is of, the path of the run's workflow file and its event as GitHub names them, the commit the run ran at, the outcome (`recorded`, the read wrote the run's results, or `refused`, the run failed a condition of the read and it wrote none), a refusal's code and words (null on a recorded read, and a table check holds the pair to the outcome), how many results the read wrote (0 on a refusal) and `read_at`.
The one writer (`specresults.RecordRead` and `specresults.RefuseRead`) inserts the row first in the transaction that writes the read's results, with `on conflict (repository, run_id, attempt) do nothing`: a second read of the same run and attempt finds the row and writes nothing, and of two readers at once the second's insert waits on the first's uncommitted row and writes nothing once the first commits.
A result such a read writes names the read as its recorder (`specresults.ReadSession`, the principal of the run's workflow, and the run and attempt read, `model.SpecCheckRecorder.Read`), a member a release before it does not know and a reader of the session and the principal alone reads past.
Only the boot's repository-rename pass writes a row after its insert: it moves a row to its repository's new name, and deletes one whose key the new name already holds (below), so a run listed under the new name finds its read; the table has no foreign key.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.
Rolling back past it is an image rollback alone.
By hand, `20261201131239_spec_check_run_reads.down.sql` refuses while the table holds a row, saying why, and changes nothing: the results those reads wrote stay in `spec_check_results`, and without the reads' record a release that carries the migration would read each run GitHub still holds the report of again and write its results a second time.
On an empty table it drops the table and deletes the version row, in one transaction, so the next boot of a release that carries the migration applies it again.

Migration `20261117093000_check_results_commit_repo` adds the nullable column `check_results.commit_repo`: the repository the record route took a result's commit to be of, written only where that is a repository the check's issue links a pull request in rather than the one the issue resolves to, and null for every other row, the rows before it included.
Such a repository is one with an open or merged linked pull request that GitHub said holds the commit, and no other: where a linked read did not answer and no repository is shown to hold the commit, no result is stored at all (`502 GITHUB_UNREADABLE`).
The results read compares an `after_merge` or `default_branch` result with that repository's branches where the column names one, and reads a `before_merge` result's pull requests through it.
A nullable column with no default rewrites no row; the ALTER holds ACCESS EXCLUSIVE on `check_results` for the catalog write alone, the previous release neither reads nor writes the column, and its census answers `0`.

Migration `20261128161114_check_results_no_role` widens the role check of `check_results` to take the empty string beside every role of a-z and - it took: the role of a result stored with no role, which is a session's that holds no role of its recording issue, a session's whose credential does not prove it on a project that records proven sessions, and a person's (dispatch://INFRA-3994).
It drops `check_results_role_check` without `cascade` and adds it back `not valid`, so it reads no stored row: none can fail a check wider than the one it was written under.
Both are the census's catalog-only `alter table` forms, so the migration is exempt from the table size limit at any size, it holds `check_results` `ACCESS EXCLUSIVE` for the catalog write alone, and its census answers `0`.
The release before it writes only roles of a-z and -, which the wider check takes, so the two run against it at once.
Rolling back past it is an image rollback alone; once a row holds the empty role, the narrower check cannot be put back without refusing that row.

Migration `20261125125702_after_merge_states` stores merge metadata, commit ancestry answers and deploys for result comparison.
`pull_request_heads.merge_commit_sha` defaults to `''`, and `merged_at` is nullable.
They hold the merge commit and GitHub's merge time.
A merged row takes both from its `pull_request` envelope or GitHub's answer.
A write without merge fields keeps their stored values (`delivery.UpsertPullRequestHead`).
An open row stores neither, because GitHub's open-pull-request `merge_commit_sha` is a test merge.
Stored merges sort by `merged_at`, newest first, then number (`delivery.Attributor.MergeOfIssue`, `MergeIn`, `delivery.LandingOf`).
The results reader fills missing times before choosing a merge.
If a needed time remains unknown, the merged set stays unordered.
`event_at` records an attribution update, not a merge time.
`delivery.AttributionRuleVersion` is 12, so reconciliation offers each stored merged row once more.
Rule 8 breaks a tie between candidates by issue key in byte order.
Rule 10 stops the attribution at the first source that names an issue, so a merged row a later source credited before rule 10 is judged once more.
Rule 12 makes a cited GitHub issue whose linking issue resolves to another repository, or to none, no candidate, so a merged row that rule 10 credited to nobody for such a citation is judged once more, from its branch and its trailers.
Each pass offers at most `delivery.RejudgedHeadsPerPass` rows, whose refresh reads both columns from GitHub.
`pull_request_heads_merged_head_ref` indexes `(lower(repo), head_ref)` for merged rows.
It finds merged pull requests whose head was an integration branch, so the reader can follow its recorded landing.
`commit_holds` records whether a commit holds a merge, keyed by lowercased `(repo, commit_sha, merge_sha)` (`delivery.Branches.CommitHolds`).
Commits cannot change, so both yes and no persist.
A failed read is never stored.
`deploys` records each program's build and deploy time.
Each row names `commit_sha`, lowercased `repo`, `deployed_at`, and its writer in `recorded_by`.
`program` is 1 to 64 characters of `a-z0-9-`.
`source` is `delivery_run` or `route`.
`deploys_run` allows one delivery row per run, unique on `(source, run_id)`.
A route row is a deploy posted to Dispatch.
A program's current row has the latest `deployed_at`, then the highest `id` (`deploys_newest`).
`delivery_runs.run_attempt` is nullable and stores GitHub's actual attempt.
Existing rows remain unknown until a later GitHub event or listing supplies it.
Regular reconciliation repeats its last hour (`reconcileOverlap`).
The existing backfill progress keys do not restart for this column.
An older row outside those reads can remain unknown indefinitely.
A GitHub answer that omits the attempt also leaves it unknown.
Dispatch never substitutes attempt 1.
`deploys.run_completed_at` remembers the delivery completion already processed.
A same-build delivery rerun advances this marker without moving `deployed_at`, so replay cannot replace a later build.
`check_results.check_subject` and `check_program` default to `''` and retain the check attributes read during recording.
They determine which open issues receive deploy events, not the check verdict.
`check_results_live` indexes rows naming a subject.
This build refuses writes introducing either attribute to a document without it.
It backfills nothing.
The rename pass writes `commit_holds.repo` and `deploys.repo` (below).
New columns have constant defaults or none, so they rewrite no rows.
Each ALTER takes ACCESS EXCLUSIVE and each index on an existing table SHARE while it reads the table, and the migration transaction holds both until it commits.
The previous release names insert columns and ignores these fields, so both builds can run together.
Its census answers `0`.
An image rollback leaves these tables and columns intact.
`20261125125702_after_merge_states.down.sql` removes them by hand, with no process of this release serving.
It loses stored holds, deploys, merge commits, merge times and marks.
It deletes the migration's version row, so the next boot of this release applies it again.

Migration `20261128154633_delivery_pull_requests_trailer_keys` adds `delivery_pull_requests.attribution_body_trailer_keys` and `attribution_commit_trailer_keys`, nullable `text[]`: the keys a pull request's `Dispatch:` trailer lines name in its body and in its commit messages, which the attribution ranks above every key the same text only mentions (`dispatchTrailer` in `delivery/attribution.go`).
They are read from GitHub with the other four attribution inputs, so `AttributePullRequests` judges a stored row by the same rule as its head row.
A row stored before the migration holds null in both, and so does a row whose inputs the previous release stores while both builds run, or after an image rollback, since its writes name neither column.
The attribution reads null as no trailer, so such a row would be judged by its mentions alone while its head row is judged by its trailer: two rows of one pull request disagreeing for good.
So the backfill reads it from GitHub once more (`ListUnreadAttributionPullRequests`, `StoreAttributionInputs`): it takes a complete row whose title keys or body trailer keys are null, where it took one whose title keys are null alone, newest merge first and within its call budget, about 58 rows a pass (`attributionBackfillCalls`).
Every write of this build stores all six inputs or none, so the body trailer keys stand for both.
The same migration adds `attribution_inputs_stale`, `boolean not null default false`, which an `edited` envelope of a merged pull request sets (`delivery.ForgetAttributionInputs`): the backfill reads such a row again too, and its stored inputs stay until that read replaces them.
Only a read that began after the edit's forget ends the mark: the forget moves the row's `updated_at`, and the backfill stores only while the row holds the `updated_at` it listed (`delivery.StoreAttributionInputs`), so a read already in flight when the edit arrived stores nothing and the next pass reads the edited text.
A backfill read that GitHub answers gone (404, or no installation) marks only a row whose inputs were never read unfetchable (`MarkPullRequestUnfetchable`); a row with stored inputs stores them back under the same `updated_at` guard, an empty array in place of a null trailer column, which ends the stale mark (`delivery.StoreAttributionInputs`), so the timeline's metrics keep reading a complete row and the backfill does not ask again.
The migration replaces `delivery_pull_requests_attribution_unread` (`0085`) to follow that condition.
The release before this one keeps working across the drop: its backfill's condition is `attribution_title_keys is null and not partial and unfetchable_at is null`, which implies the new predicate, so the new index serves it with the test on the title keys left to the recheck, and an index decides a plan and never an answer.
The two nullable columns with no default are a catalog write alone and rewrite no row.
The ALTER takes `ACCESS EXCLUSIVE` on `delivery_pull_requests`, and the runner's one transaction holds it until the commit, so every read and write of the table waits through the `drop index` and the build of the new index over the delivery population's merged pull requests; the new index's predicate names the new columns, so it cannot be built before the ALTER.
Its census answers `0`.
The previous release names its insert columns and ignores these, so both builds can run together, and an image rollback leaves them in place.

Migration `20261128191029_pull_request_heads_merged_unread_any_issue` rebuilds `pull_request_heads_merged_unread` partial on `state = 'merged' and checked_at is null`, where `20261111060005` made it partial on `issue_key is null` as well.
The reconcile's merged arm now takes a merged row no read has reached since its last write whatever its issue (`delivery.ListStalePullRequestHeads`), since an incomplete write keeps the row's issue and leaves the row unread (`delivery.UpsertPullRequestHead`): a merge whose envelope carried a cut body or named no head repository kept an earlier read's issue, and the time of that read, so the arm never offered it again.
The release before this one keeps working across the drop: its unread term is `state = 'merged' and issue_key is null and checked_at is null`, which implies the new predicate, so the new index serves it with the test on `issue_key` left to the recheck, and an index decides a plan and never an answer.
`drop index` takes `pull_request_heads` in `ACCESS EXCLUSIVE` first and the runner's one transaction holds it until the commit, so every read and write of the table waits through the build of the new index, over a table that holds a row per pull request Dispatch has seen an event for.
The new index is not built first under a name of its own: that order holds `SHARE` and then asks for `ACCESS EXCLUSIVE`, and a head write that records an attribution move holds `ROW SHARE` from its `for no key update` read while its insert waits behind the `SHARE`, which is a deadlock Postgres breaks by aborting one side, and the runner does not retry a migration aborted that way.
Its census answers `0`.

`pull_request_link_reads` holds one pending attribution per pull request, keyed by lowercase canonical `repo` and `number`.
An issue link change or an incomplete head repair writes a generation from `pull_request_link_read_generations`.
The window settles a read only when the selected generation still matches.
The rename pass moves the entry to the new name and folds it into any entry already present.
An index on `(repo, due_at)` serves the window's selection of due reads.
A new table and sequence: nothing existing is read, locked or rewritten, and the release before this one neither reads nor writes them, so both builds can run together; a link a process of that release writes owes the window no read, and the delivery reconcile's pass reads that pull request's head row.
Its census answers `0`.

Migration `20261202010920_pull_request_window_facts_closed_head` adds the nullable `closed_head` column.
The window records the head of a pull request it reads as closed or merged under the same write fence as its other facts.
The stack does not include that pull request while the observation applies.
The migration adds no default or check and rewrites no rows.
The runner bounds acquisition of the table lock.
The migration holds it through commit.
Older builds ignore the column.
A newer build waits for an open read or a newer open event to clear an observation that an older build leaves in place.
Its census answers `0`.

Migration `20261129203708_pull_request_heads_open_unread` sets `checked_at` to null on every open row of `pull_request_heads`, once.
From this release the reconcile's head pass reads an open row only while no read has decided it (`delivery.ListStalePullRequestHeads`), where it read every open row again once its read was 4.5 minutes old.
That re-read was the one repair of an open row stored wrong and stamped: a closed pull request an earlier release stored as open from an event's action, and a row an older attribution rule judged.
Unread, each open row is read once by the first passes of this release, at most `delivery.PullRequestHeadBatch` (200) a pass, and then not again until a write leaves it unread.
The release before this one reads an unread open row as it reads one read long ago, so both builds can run together.
The update takes `ROW EXCLUSIVE` on `pull_request_heads` and a lock on each open row until the runner's one transaction commits, so a head write of an open pull request waits for that commit.
Its census answers `0`.

Migration `20261130021129_pull_request_heads_ci_read` adds `pull_request_heads.ci_read_sha`, the head commit the CI reconcile last took up for the row (CI reconcile, above), and `pull_request_heads_ci_unread`, a partial index on `(event_at, repo, number)` where `state = 'open' and ci_read_sha is distinct from head_sha`, which holds exactly the rows `cireconcile.unreadHeadsQuery` reads.
No writer of the row's head touches the column, so a write that moves `head_sha` leaves the head unread for CI.
The column is null on every row the migration finds, so the first passes of this release take up every open head once, at most `cireconcile.UnreadPerPass` (500) a pass, and stamp a head the webhooks recorded with no GitHub call.
An added nullable column with no default writes no row; the index is built in the runner's one transaction under `SHARE` on `pull_request_heads`, over the open rows alone.
The release before this one neither reads nor writes the column and rolls beside this one.
Its census answers `0`.

Migration `20261116163813_issue_role_holders` creates `issue_role_holders`, the session that holds each Legion role of an issue, which the Legion daemon publishes (`PUT /api/v1/issues/{key}/role-holders` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The key is `(issue_key, role)`, and a unique index on `(issue_key, session)` keeps a session to one role of an issue.
The `role` check names the six Legion roles, and a row goes with its issue.
The results route reads the table in the write transaction of a result (`POST /api/v1/issues/{key}/results` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), so that the stored role of a result is the role that its session holds on the recording issue, and no role where it holds none; the release that added the table stored the role the request named.
A new table: the foreign key holds `issues` in `SHARE ROW EXCLUSIVE` for the migration's transaction, so an issue write waits behind it while a read does not; otherwise nothing existing is read or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261125002856_issue_role_holders_daemon_proven` adds `issue_role_holders.daemon_proven`, `boolean not null default false`: whether the credential that wrote a pair held `legion-status` and proved a daemon's session, which only a daemon's own broker token does.
That session is `legion-daemon:<project>` of the issue's project, or `legion-daemon:<P>` of another project's daemon whose token names `P`.
`PUT /api/v1/issues/{key}/role-holders` writes it on each pair that a publication stores, a pair that it keeps unchanged included, with `DISPATCH_LEGION_STATUS_SCOPE` on or off (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A row stored before the migration reads unmarked (`false`), and the next publication of its issue from the daemon's own token marks it.
With `DISPATCH_LEGION_STATUS_SCOPE` on, R26 lets the write of a Legion issue's status by the architect that owns the issue through only where a marked pair names that architect.
The constant default rewrites no row, so the ALTER holds `issue_role_holders` `ACCESS EXCLUSIVE` for the catalog write alone.
The previous release neither reads nor writes the column: a pair that its publication inserts takes the default, unmarked.
The migration's census answers `0`.

Migration `20261120131444_parent_status_fix` creates `parent_status_fix`, the record that the one-time parent status fix ran on this database (Running more than one process, above).
It holds one row at most: `id` is always true, which its primary key and its check hold it to.
`ran_at` is when the fix wrote the row, by the database's clock.
`unlinked` counts the issues that the fix unlinked from a `done` parent, and `moved` counts the issues that it moved to `in_progress`.
With `DISPATCH_PARENT_STATUS_RULE` on, the process that runs the fix writes the row after the fix's last change commits, and every process serves only once the row is there (`api.RunParentStatusFixAtBoot`).
A boot that finds the row runs no fix, also after the setting was off for a time.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261120204136_spec_writer_guard` adds `projects.proven_sessions`, `boolean not null default false`, the project's proven-sessions setting (`PUT` and `DELETE` for `/api/v1/projects/{key}/proven-sessions` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), and creates `project_role_holder_marks`, one row for each project whose role holders Dispatch has taken a publication of (`PUT /api/v1/issues/{key}/role-holders`).
The check of who writes the spec and the Verification document of an issue that Legion runs reads both (`403 DOCUMENT_WRITER_NOT_ARCHITECT`, Document errors below): it holds only the issues of a marked project, and the setting decides whether an architect's session must be proven.
The role-holder route writes the project's row of `project_role_holder_marks` in the publication's transaction, and nothing deletes it; the migration marks each project that already has a row in `issue_role_holders`, as its next publication would.
The mark is a table of its own and not a column of `projects`: a write of a `projects` row from the role-holder route would take that row's lock under the issue's owner lock, while an issue create takes the project's owner lock and then waits for that row to number the issue, the order that deadlocked (`internal/dispatch/api/project_gated_steps.go`).
The setting is off by default, so every project keeps the behaviour it has until a `PUT` turns it on, and a project the previous release inserts, naming its own columns alone, reads as off.
A column with a constant default writes the catalog alone and rewrites no row; the `ALTER` holds `projects` `ACCESS EXCLUSIVE`, and the foreign key its `SHARE ROW EXCLUSIVE`, until the migration commits, the fill included.
The previous release neither reads nor writes either, and the census answers `0`.

Migration `20261121043859_request_key_steps` creates `request_key_steps`, one row for each committed step of a keyed status change (`POST /api/v1/issues/{key}/status-change`), in the order the steps committed.
A row holds the step's entry as the route answers it, its issue included, so a repeat of the call answers each issue as its step's write answered it, rather than as it stands then.
A row of a step of an option also holds, in `moved`, what that step changed, which the comment on the issue the call names lists; `moved` is null for the step of the issue the call names.
The head of the call's recovery point stays in `request_keys.recovery`, and a row goes with its key through the foreign key's cascade.
Each step adds one row, where the step would otherwise rewrite a growing value in the key's row.
A new table: the foreign key holds `request_keys` in `SHARE ROW EXCLUSIVE` for the migration's transaction, so a keyed request's claim waits behind it while a read does not; otherwise nothing existing is read or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261124122030_issue_role_holders_any_role` widens the `role` check of `issue_role_holders` from the six Legion roles to the role grammar, `^[a-z][a-z0-9-]{0,31}$` other than `controller`, the names `legionclaim.IsRole` takes: a role a Legion deployment defines in its settings holds a role of an issue as the six do, and the route takes it (`PUT /api/v1/issues/{key}/role-holders` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The check is dropped without `cascade` and added back `not valid`, so no stored row is read: each was written under the narrower check.
It narrows nothing, so it rolls: the release before it writes only the six, which the wider check takes, and reads a role as text.
Both statements are catalog-only, so the census exempts it from the table size limit at any size, and its census answers `0`.

Migration `20261117190118_events_owed_keys` adds `events.owed_keys`, nullable `text[]` with no default: what an event still owes once the outbox's last record of it was written (`recordBatch`, `owedKeys`).
It holds the key of each destination of the event's list that no batch has reached, the owner's topic family spelled `topic-family`, a session's own subject and a role's topic by their subjects, and `any-session` beside them when the event's recipient read failed;
an event the record publishes owes nothing, an empty array, and so does one the outbox cannot read: a row it read but cannot publish (its list holds a null, or its actor or payload does not decode), and a row that does not scan, which the batch still knows by its id and its owner's `last_seq`, the first two columns it reads;
an event no record has written it for holds null.
The record writes the column only while the publisher hold is its own, so a record made after its process lost the hold leaves it as it was, on an event it publishes too, where nothing reads it: both rules read unpublished events alone.
The same `ALTER` adds `events.owed_seq`, nullable `integer`: the owner's `last_seq` the batch that wrote `owed_keys` read beside the routing they come from, written with them and only with them.
A copy of a mention - the API's own send and the outbox's fallback row - waits behind every earlier event of its owner that still owes a send its session may take, or whose `owed_seq` is behind the owner's newest event - a write since the record may have made the session a destination of it (`model.MentionCopyHolderSQL`, read with the role routes in one statement, `model.MentionCopyRuleSQL`) - and null owes the topic family, so an event written before the migration holds those copies until the outbox records it again or publishes it.
The newest event is the newest that is no pending subscription command, which makes no session a destination and which no batch reads, so it leaves the record current.
The read walks `events_outbox_owner`, and reads the owner's newest seq once, backwards over its unique `(owner, seq)` index: the subquery ends with `offset 0`, so the planner does not run it again for each earlier event.
The columns are a catalog change that rewrites no row, and the `ALTER` holds `events` `ACCESS EXCLUSIVE` for that alone; its census answers `0`.
The previous release neither reads nor writes them, so the two roll side by side.
An event that release records keeps the values this release wrote last, or null, and every event written since - by either release - moves its owner's `last_seq` past them, so a copy this release sends waits until this release records the event again: while the previous release holds the publisher hold, copies on an owner with an unpublished earlier event wait longer, and pass none of its events.
This release also writes both again for every unpublished event a batch reads not due, when either changed.

Migration `20261120021308_search_text_versions` creates two new tables, which the keyword fill writes (Background loops, above) and a search at a past time reads (Search, below).
`search_text_versions` holds one row for each version of the text that keyword search reads of an issue, a comment, an issue message or an ask.
Its key is `(kind, id, event_seq)`, and a new version is a new row.
A row is updated in one case alone: the fill's re-read, below, writes again the rows a fill of a lower rules version decided otherwise than this build's rules.
`search_text_versions_fill` holds the fill's one cursor row, with the reach the fill stored, the holder that wrote the last batch, and the version of the event rules that wrote the rows up to the cursor.
`search_text_versions_item_start` on `(kind, id, started_at)` serves the relation's test for a later version of the same item.
`search_text_versions_search` is a GIN index on the vector with `fastupdate = off`, so a search never scans a pending list and an insert never empties one.
Neither table has a foreign key: a key locks the table it names, and a version is history that a later change to its item must not follow or refuse.
It is a new-table migration: it holds only `create table` and `create index` on the two new tables, the release before it neither reads nor writes them, and its census answers `0`.
No migration writes a row of either table.
At production's counts the table and its indexes take about 2 GB (1.9 GB measured on real text, 2,134 MB on the keyed copy) and grow by 30 to 40 MB a day, which is above the census's 1 GiB limit.
So once the table is filled, the census refuses a later migration that names it unless the census admits every statement of that migration.
A change to its shape is a new table that the fill writes again.
The cursor row's `rules` holds the lowest version of the event rules that wrote the rows up to the cursor: each batch keeps the lower of its own version and the one stored, so a newer build that takes the hold after an older one does not hide the older one's events.
Version 2 reads, besides version 1's, `message.edited`, `comment.deleted` and `message.deleted`, and takes a cut post body from the post's body history (`post_body_history`).
A version 1 fill that runs beside a version 2 build during a roll passes over the events of those three types and reads a cut body from a post's row after a later edit or delete changed it; and it lowers `rules` to 1.
So a batch of version 2 that finds `rules` below 2 reads again before it writes past the cursor (`textversions`' `rereadBatch`), in batches bounded as the fill's are, each after the pause and before the rest:
every event of the three types up to the cursor, decided against the row its post held just before it, each version written unless the table holds it;
and each row of a post with a later edit or delete whose body its event cut and that was read from another source than the post's body history, written again as version 2 decides it.
Its last batch raises `rules` to 2, and only it does: a re-read stopped before then, or a later version 1 batch that lowers `rules` again, has the next version 2 batch read again from the log's first event, which writes nothing twice.
Only a build with version 2 writes an event of the three types, so every one in the log was written by the roll that brought them or later, and the re-read misses none.
Its read takes the events of the types that change a post's text through `events_post_text_changes` (below), under a batch's statement time.

Migration `20261121160853_events_post_text_changes` creates `events_post_text_changes` on `events (id)` where the type is `comment.deleted`, `comment.edited`, `message.deleted` or `message.edited`: the events the keyword fill's re-read reads, in id order, which it took from a scan of the whole log before, 7.4 s of an 8.0 s re-read at 900,000 events.
The re-read's statement names the same list as text, not as a bound argument, so a generic plan proves the predicate too (`textversions`' `rereadLogTypes`, held to the migration and to the plan by `TestTheReReadsLogReadUsesItsIndex`).
It is built `concurrently` and non-transactional, as `20261111002444_events_person_words_with_declines` is, so it holds off no write to `events`; its census answers `0`.

Migration `20261102122300_pull_request_heads` creates `pull_request_heads`, the newest head Dispatch holds of every pull request it has seen an event for, so a recorded result can say whether it ran at the commit the work stands at.
This is not `delivery_pull_requests`, which keeps the merged pull requests of the delivery population and no head commit:
this table holds open ones too, by any author and in any repository, one row per pull request.
A row names the `repo` and `number`, the repository under the canonical name it is called today (`refs.Renames.Canonical`, over the rename pairs the server read at boot), so one repository stored under two names keeps one row and one attribution (`20261105075455_repo_projects_renamed_to`, below);
then the `head_sha` (on a merge, the final head of the merged work), the `head_ref` and `base_ref`, the `state` (`open`, `closed` or `merged`), the `issue_key` Dispatch's attribution picks and which of its five sources named it, the title and URL, the pull request's `updated_at` as the event reported it, and when the reconcile or a read-through last read it through the App.
That key comes from the first of the five sources that names an issue Dispatch holds: of that source's issues, the first that resolves to the repository the pull request is in (`attributionCandidates`, which answers that source's issues alone, `firstHeldCandidate` and `attributionHeld` in `delivery/attribution.go`).
A key that names no issue Dispatch holds names nothing, so the walk goes on past it to the next source.
Within the title and body, and within the commit messages, a key on a `Dispatch:` trailer line ranks above every key the same text only mentions (`dispatchTrailer`), so a trailer that names an issue stops the walk before a mention is reached: a body whose trailer names another repository's issue is attributed to nobody, not to an issue of its own repository its prose mentions.
A commit message's trailer lines are read below its subject line alone (`commitTrailerKeys`): a subject is the commit's title, so a commit titled `dispatch: keep the rows` declares no issue, and the keys its subject names are mentions.
A pull request with no trailer, titled after another repository's issue and then its own, therefore keeps its own, since both keys are in one source.
A pull request whose first naming source names no issue of its repository is attributed to nobody, with the source `none`, rather than to an issue a later source mentions, and the commit messages are read only where no earlier source names an issue.
A GitHub issue the body cites is no naming source where the issue that links it resolves to another repository or to none (`attributionCitedHeld`): a bare `#N` names whatever issue links that number, so the walk goes on to the branch and the trailers, and an edit that adds such a `#N` to a body moves no pull request to nobody (`delivery.TestACitationWhoseLinkingIssueFailsTheHoldDoesNotStopTheWalk`).
A pull request whose head branch is in another repository is attributed to nobody as well (`headInOwnRepository`).
The hold is the server's own repository-resolution rule spliced into the statement that reads the candidates (`refs.IssueRepoTerms`, `attributionCandidatesQuery`), so the attribution and the issue page cannot disagree, and of a pull request's first naming source the best candidates up to the [attribution candidate limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) are the ones read (`attributionCandidateBound`).
One rule picks both attributions: this row's `issue_key` (`headAttribution`) and the issue of a `delivery_pull_requests` row, which the reconcile resolves again from the database alone (`AttributePullRequests`).
That row's inputs are read from GitHub at the merge, and again after each `edited` envelope of the merged pull request, which marks them stale for the attribution backfill (`delivery.ForgetAttributionInputs`, before the head write and under the repository's canonical name, so a failure of it hands the envelope back as a failed head write does): an edit of a merged pull request's title or body moves both rows, where it moved the head row alone before.
Raising `delivery.AttributionRuleVersion` is how a change to that rule reaches the open and merged head rows already stored, as rule 10's stop at the first naming source does.
An older event arriving after a newer one leaves the row as it is.
The reconcile reads an open or merged row only while no read of GitHub has decided it, and once per rule version (`delivery.ListStalePullRequestHeads`); it reads no row a read has stamped on a timer.
GitHub's `pull_request` events carry every change of an open pull request (a push is `synchronize`; a close, a merge and a rename of its head branch are `closed`; a reopen is `reopened`; a new base branch is `edited`), the intake writes the row from each, the redelivery sweep (`internal/dispatch/redeliver`) sends again a delivery the listener failed for the 72 hours GitHub keeps it, and the intake's durable keeps what reached the stream while no process consumed it.
Which writes leave a row unread is listed once, at `delivery.UpsertPullRequestHead`.
No write un-merges a merged row.
The head pass offers open rows an older rule judged before merged ones, at most `delivery.RejudgedHeadsPerPass` (50) a pass, after the unread rows.
Its limits are stated once, at `delivery.ListStalePullRequestHeads`; among them, a close or a merge whose delivery was lost and that no branch push carries — a close that keeps its head branch, a rebase merge, a pull request a batch merged whose number its base push does not name, and one whose push was lost too — leaves the row open, and its issue's checks held back, until that pull request's next event.
That head pass runs whether or not the deployment has delivery settings, and before the deploy repository's permission check (`Reconcile.runOnce`):
a recorded result is compared with those heads in every deployment, and behind the settings the pass never ran in one that had none, so a result recorded at a head a later push replaced went on standing at it for ever.
A failed head pass is logged, and named in `delivery_settings.last_error` beside the other steps' failures when the pass reached them.
The head pass also takes every merged row that no read of GitHub has reached since its last write, whatever its issue, and every open or merged row an older rule judged, and offers such a row once after each write that left it unread and once per rule version (`20261128191029_pull_request_heads_merged_unread_any_issue` above, `delivery.AttributionRuleVersion`, `20261105070440_pull_request_heads_attribution_rule` below).
A pull request merged under an older rule keeps whatever that rule concluded, and nothing else ever looks at a merged row again, so without that arm a result at such a merged head would stand at no basis, or at the head of an issue the pull request no longer names, for good.
The row is written outside the reconcile by the `pull_request` envelope, and by the read-through made for a commit that heads no pull request Dispatch knows (`delivery.Attributor.ReadThroughCommitPulls`):
a recorded result makes one, and so does the read of an issue's results, which spends at most one such read per repository and commit every `delivery.CommitPullReadStaleAfter` (`GET /api/v1/issues/{key}/results` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
`pull_request_heads_issue_head` answers the heads one issue's checks are compared with, `pull_request_heads_open_stale` the reconcile's open rows, `pull_request_heads_merged_unread` and `pull_request_heads_merged_rule` its merged rows
— the first partial on `state = 'merged' and checked_at is null` (`20261128191029_pull_request_heads_merged_unread_any_issue`), the second on `state = 'merged'` and keyed by `attribution_rule` (`20261111060005_pull_request_heads_merged_rule`)
— and `pull_request_heads_repo_head` (`20261105112616`, below) the question the results read asks before it reads GitHub:
whether any open or merged stored pull request has this commit of this repository as its head.
A new table, as above; its census answers `0`.

Migration `20261202061244_pull_request_closes` records the comment ID, when Dispatch marked the close request as sent, and when the attempt was refused, dropped or recorded closed.
It saves the issue status that Dispatch checked before its latest close request, or the status at attempt creation if it sent no close request.
It keeps one row per pull request, issue, rule and entry, using the issue's status-entry event for `done` and `backlog` or GitHub's last update time for `idle`.
Its census answers `0`; the previous release neither reads nor writes the table.

Migration `20261102122400_default_branch_commits` creates `default_branch_commits`, what Dispatch's GitHub App answered about one commit of one repository: whether the repository's default branch carries it.
It cached the answer the results read asked for while that one question decided an `after_merge` and a `default_branch` check alike, a yes kept for good and a no re-read after five minutes.
`20261107234701_branch_commits` below took that answer over, keyed by the branch as well and seeded by a merge with its own merge commit on the base branch, and `20261110004829_drop_default_branch_commits` drops this table.
A build from before `20261107234701`'s release still serves on the schema that drop leaves, but its results read finds no cache: every `after_merge` and `default_branch` check reads GitHub on each results read, and logs `dispatch: read a commit's default-branch answer` and `dispatch: record a commit's default-branch answer` at WARN.
A new table, as above; its census answers `0`.

Migration `20261107234701_branch_commits` creates `branch_commits`, what Dispatch's GitHub App answered about one commit of one branch of one repository: whether that branch carries it.
A result for an `after_merge` check stands at a commit on the branch the check's issue's pull request merged into or on the repository's default branch, and one for a `default_branch` check only at a commit on the repository's default branch, so the question the results read asks names a branch and the answer is kept under one; the answer is read when the results are read, never written by a push, so this cache keeps those reads off GitHub.
Its primary key is `(repo, branch, sha)` — the repository, the branch as GitHub names it, and the 40-hex commit — with `on_branch`, GitHub's answer, and `checked_at`, when it was read.
A yes is kept for good, since a rewrite of a branch does not undo that the work reached it, and a no is re-read after five minutes, on every branch alike, since a commit merges later.
Recording a merged pull request writes one row of its own: the merge commit is on its base branch, which GitHub's merge proves and nothing can prove later (`delivery.UpsertPullRequestHead`): in a repository that deletes a branch when its pull request merges and merges by squash, no later compare read can show that commit on the base, and the default branch holds a squash of it instead.
Merges recorded before this release get no such row and nothing backfills them, the merge commit being carried only by the merge event, and neither do merges a process of the release before this one records while the release rolls, since that build writes no `branch_commits` row; on 2026-11-08 no issue that merged into another base holds an `after_merge` result, so that set is empty.
It is a new table and not a `branch` column on `default_branch_commits`, whose primary key was `(repo, sha)`, because a Dispatch release rolls: the release before this one ran `insert ... on conflict (repo, sha) do update` against that schema, and widening that key would have left that statement targeting no unique constraint, so every such write would have failed, while that build's single-row read could have answered another branch's yes as the default branch's.
So the release that added this table wrote nothing to `default_branch_commits` and left it as it was.
The table starts empty, with no backfill: a `default_branch_commits` row named no branch, and the default branch it was asked about may since have been renamed, so no backfill could be faithful and every answer is earned again with one GitHub read.
A new table, as above; its census answers `0`.

Migrations `20261105093500_user_threads_dismissed_at` through `20261105093507_user_agent_thread_dismissed_clear` are the Inbox's dismissal:
a thread stays in a person's Inbox, read or not, until they dismiss it.
`20261105093500` adds `user_threads.dismissed_at`, nullable with no default and no backfill, so the statement writes the catalogue row and nothing else:
no rewrite, no row read, and `ACCESS EXCLUSIVE` for that write alone.
`20261105093501` replaces `user_threads_record` with the same function plus one assignment, so the statement that moves the other participants' `replied_at` on a write by somebody else clears their `dismissed_at` when that write is newer than it;
`create or replace function` locks the function's own catalogue row and no table at all.
`20261105093502` and `20261105093503` create `user_threads_inbox` on `(login, replied_at desc, thread_id desc) where replied_at is not null and dismissed_at is null`, the Inbox list's read, and `user_threads_dismissed` on `(login, dismissed_at desc, thread_id desc) where dismissed_at is not null`, the Dismissed view's read and the cursor it resumes from.
Each column order is its read's own, the login it narrows to and then the order it answers in, so one index scan answers a page with no sort, and each predicate is its read's own filter, so neither state scans the table.
Building either takes `SHARE` on `user_threads`, so the writes its triggers make wait for the build while its readers do not, and a plain `create index` scans the table and sorts every row the predicate keeps, read rows included.
The window is one scan and sort of `user_threads` — a row per person per thread they have written in — with no row rewritten and none refused.
These unmarked migrations run in a transaction, so `create index concurrently` cannot run inside them, as for `0148`.
`20261105093505` creates `user_agent_thread_dismissed (login, message_id, dismissed_at)`, the same mark for an Agent thread, which has no `user_threads` row to carry one, with an index on `(login, dismissed_at desc, message_id desc)` for the Dismissed view's own read of it;
the table holds no row until the migration commits, so no existing table is locked and nothing is backfilled.
Its primary key is `(message_id, login)`, that order and not the other:
the next migration's trigger deletes by the root alone, since the reply that brings a thread back does not name whoever dismissed it, and under `(login, message_id)` every session reply would scan the table.
The Inbox's own reads want one person's whole set of marks, which the `login` index answers, and a dismiss and a restore name both columns, so two indexes serve all three reads.
`20261105093507` is the Agent half's own "a write by somebody else brings the thread back", which `user_threads_record` does for a Reply thread:
a trigger on `messages` that clears a root's mark when a session replies in it after that mark, in the reply's own transaction.
Somebody else on this half is the session, the only writer the Inbox reads in such a thread, so the person's own reply from the Dismissed view leaves the thread dismissed, exactly as their own reply leaves a Reply thread's mark where it stands; a mark at or after the new reply stays.
With it, "dismissed" is what it is on the other half
— a mark exists — so no read compares two times, and the Inbox's own reads leave a dismissed root out without reading its thread, which was 66 ms of the Inbox read's 69 at 10,000 dismissed Agent threads.
`create function` takes no table lock and `create trigger ... after insert on messages` takes `SHARE ROW EXCLUSIVE` on `messages` for the one catalogue write, blocking that table's writers and no reader; neither reads or rewrites a row.
Every census in the run answers `0`, and each up-file names the lock it takes and the row count its window was judged against.

Migration `20261105014808_comments_answers` gives `comments` a nullable `answers`, the comment a reply answers, and re-states `graph_edges` with one more arm, `answers` from the reply to that comment ("Reference graph" below).
A comment write stores the thread head in `reply_to` and the comment it answers in `answers`.
A read of the thread head follows `reply_to`.
A focused read of a reply also follows `answers` below it.
Earlier replies without an `answers` value still follow `reply_to`.
A reply whose `answers` and `reply_to` name the same comment is listed once, by `replies_to`, wherever `replies_to` is listed;
an explicit `answers` query still lists it.
A reply listed under a current comment block is not also listed as an answer to the whole comment, including when that comment is nested;
explicit `answers` queries still return it.
The column is nullable with no default, a catalog change that rewrites no row, and its foreign key to `comments(id)` matches `reply_to`'s (`0001`), so the add holds `comments` `ACCESS EXCLUSIVE` for milliseconds and the partial index `comments_answers` holds `SHARE` while it builds.
Migration `20261105083800_comments_answers_text` adds the partial expression index on `answers::text` used by graph reads and backlink counts, retaining the UUID index for foreign-key checks.
It holds `comments` `SHARE` while the index builds, rewrites no row, and its census answers `0`.
Re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE` for the migration's short transaction, so a reference read waits behind it.
The arm list it re-states is `20261101183525`'s, with the new arm beside the comment reply arm, and it is the arm list a later migration re-states from.
The release before it names the column in no statement and writes every reply with `reply_to` alone, so a reply written during the roll, or after a rollback, carries no `answers` and reads as a reply to its thread's head, which is what every release before this one shows.
It refuses and rewrites no row; its census answers `0`.
Rolling Dispatch back past it is an image rollback alone;
`20261105014808_comments_answers.down.sql` is the by-hand script that also drops the column, which loses which comment each reply answered.

Migration `20261105070440_pull_request_heads_attribution_rule` gives `pull_request_heads` a not-null `attribution_rule` defaulted `0`, the rule that last judged that row's `issue_key` and `attribution_source`, as `delivery.AttributionRuleVersion` numbers it.
`0` is what every row written before the column has:
the rule that took the first candidate the five sources named outright, whatever repository that issue resolved to.
A merged row is the one row nothing revisits:
an open row came round at every reconcile pass of one process, each starting at most five minutes after the one before it ended (until `20261129203708_pull_request_heads_open_unread`), but the merged arm took a merged row only while no read of GitHub had reached it, a merge envelope that names a head repository stamps `checked_at` as such a read, and a read-through runs only for a commit that heads no pull request Dispatch knows.
So a pull request merged under an older rule kept for good whatever that rule concluded, and one that rule credited to nobody left every `before_merge` result at its merged head standing at no basis for ever.
The column bounds the repair: the reconcile's merged arm takes a merged row credited to nobody that this build's rule has not judged, and the read stamps the row at that rule whether or not it could attribute it, so every such row stored before the deploy is judged once more and then left alone, and a later change to the attribution reaches the merged rows already stored by raising that constant by one.
The migration replaces `pull_request_heads_merged_unread` to follow the arm it serves:
`20261102122300` made it partial on `state = 'merged' and issue_key is null and checked_at is null`, and this one leaves it partial on the first two of those alone, since its arm takes such a row whatever its `checked_at` says.
`20261111060005_pull_request_heads_merged_rule` restores the third once the arm widens again, and gives the merged rows an older rule judged an index of their own.
The release before this one keeps working across that drop:
its query is partial on all three columns, so every row that query wants is in the new index, which serves it with the one test on `checked_at` left to the recheck, and an index decides a plan and never an answer, so that release answers the query correctly from a sequential scan too.
Adding a column with a constant default writes the catalog alone and rewrites no row, `not null` included;
that release neither reads nor writes the column and names its columns in every insert, so it keeps writing heads while it still serves.
The ALTER takes `pull_request_heads` in `ACCESS EXCLUSIVE` and the runner's one transaction holds it until the commit, so every read and write of the table waits through the `drop index` and the `create index` that follow, over a table that holds a row per pull request Dispatch has seen an event for.
Its census answers `0`.

Migration `20261105075455_repo_projects_renamed_to` gives `repo_projects` a nullable `renamed_to`, the full `owner/name` that mapping's repository is called today, null for one that was never renamed, which is every row the migration leaves.
One GitHub repository under two names was two repositories to Dispatch:
`sjawhar/legion` was renamed to `cybermonklabs/legion`, both names map to project INFRA, and an issue recorded under the old name was held to no pull request on the new one (`attributionHeld`) while the App, asked about the old name, answered 404 for its installation, so Dispatch could say of no `before_merge` result of such an issue where its commit stood.
The pair lives on this row because this row is where Dispatch already held the old name, the operator set it through the settings route of the release that added it, under the authority that set a mapping, and Dispatch asks GitHub nothing:
a name a repository was renamed away from cannot be read at all, so a rename is declared, never discovered.
The canonical name of a repository is the new name of its pair, else the name itself, compared case-insensitively (`refs.Renames.Canonical`, and `refs.CanonicalRepoSQL` inside a statement), over the pairs the server reads once at boot (below), and these sites read it:
both sides of the attribution's hold (`attributionHeld`) and its link sources, which compare a URL under both names of a pair (`attributionCandidates`); the repository the results route asks GitHub about (`checkIssueRepository`) and a result's linked repository (`commitRepositoryOf`, `linkedPullRequestTerms`); the key every writer of a `pull_request_heads` row uses (`Attributor.RefreshPullRequestHead`, `Attributor.ReadCommitPulls` under `ReadThroughCommitPulls`, and `Intake.recordPullRequestHead`), which re-keys a row stored under an old name and drops that row (`upsertHeadUnderCanonicalName`); the issue reference read, which finds a link under either name (`GET /api/v1/issues/resolve`, `resolveIssueRef`); and the CI reconcile, which reads every repository it covers under the name it has now, so no pass asks GitHub about a name it cannot read (`cireconcile`, `Reconciler.covered`).
A column check refuses a repository renamed to itself, and the route that wrote the pairs refused a pair whose target was itself renamed and a rename of a repository another mapping already pointed at, so the canonical name is one step away and no cycle exists.
The listener holds the other half of a rename:
`ENVOY_GITHUB_REPOSITORY_RENAMES` publishes every GitHub envelope of the current repository a second time under its former name, so the operator configures there each pair the rows hold (`packages/envoy/deploy/README.md`, "Listener configuration").
Adding a nullable column with no default writes the catalog alone, so it holds `repo_projects` in `ACCESS EXCLUSIVE` for milliseconds and rewrites no row;
the release before it neither reads nor writes the column and names its columns in every insert, so it keeps writing mappings while it still serves.
Its census answers `0`.
From the release of `20261119000230_projects_default_repo` (below) on, no route writes the column, and the server reads it once, at boot.

Migration `20261119000230_projects_default_repo` gives `projects` a nullable `default_repo`, the project's default repository:
the `owner/name` an issue of the project resolves to when neither the issue nor an issue above it names a repository (`refs.IssueRepoResolved`), and null for a project with none.
Its check holds a value to the form `parseIssueRepo` writes, never empty and in lower case.
In the same transaction it copies into the column the repository of each `repo_projects` row that carries `is_default`.
`repo_projects_default_per_project` (`0113`) holds those rows to one for each project, so every issue resolves to the repository it resolved to before.
The migration reads `repo_projects` and writes no row of it.
So a Legion daemon that still reads `GET /api/v1/settings/repo-projects` at boot, and a build rolled back to the release before this one, find the rows as the migration left them.
Neither of them sees a default that is set after the migration, which is on the project alone.
A default that the release before this one writes to `repo_projects` while the release rolls stays in `repo_projects` alone, and this release does not read it.
The release before this one names its own columns of `projects` in every read and write, so it serves on this schema, and a project it creates has no default repository.
The `ALTER` holds `projects` in `ACCESS EXCLUSIVE` to commit, the copy included, over one row for each project, and the copy reads `repo_projects` under `ACCESS SHARE`.
Its census counts the defaults the column's check would refuse, an empty name or one not in lower case, because the copy of one fails the migration and the boot with it.
The copy itself counts for nothing, by the rule `0133` states: it fills a column only this release reads and changes no value any reader had.

The same release ends every write of a rename pair, the `renamed_to` of a `repo_projects` row.
The server reads the pairs once, at boot, after it migrates (`store.ReadRepoRenames`), with both names of each pair in lower case, and it reads no pair once the table is gone.
It gives that one value, which nothing changes after the read (`refs.Renames`), to every reader of a repository name, so no other statement names `repo_projects` for a rename.
A read that fails is logged at ERROR and counted as a failure of the pass below, and the server then serves with no pairs.

Before it serves, the boot writes the new name of each pair in place of the old name in every stored repository field of Dispatch (`store.RewriteRenamedRepositories`, a boot task bounded at 30 s), but for the fields it never writes (below).
It writes twenty-three lines of fields in this order, each line in one transaction:
`issues.repo`, `projects.default_repo`, `issue_facts.repo`, `check_results.commit_repo`, `issue_external_links.url`, `pull_request_heads.repo` and `.url`, `pull_request_closes.repo`, `pull_request_reads_owed.repo`, `pull_request_link_reads.repo`, `pull_request_attribution_moves.repo`, `commit_pull_reads.repo`, `branch_commits.repo`, `commit_holds.repo`, `deploys.repo`, `delivery_pull_requests.repo`, `.url` and `.attribution_cited_issues`, `delivery_runs.repo` and `.url` with `delivery_run_jobs.repo`, `delivery_run_warnings.repo`, `delivery_changes.repo`, `delivery_settings.deploy_repo` and `.excluded_repos`, `delivery_reconcile_progress.scope`, `architecture_sources.repo`, `ci_reconcile_passes.cursor_repository` and `spec_check_run_reads.repository`.
A `pull_request_texts` row names its head row by a foreign key with `on update cascade` and `on delete cascade`, so it follows that row's new name, and goes with a head row the pass deletes.
A name matches when its lower case is the pair's old name.
A URL matches when its host is `github.com` or `www.github.com` and its first two path segments are the old `owner/name` in any case, and the pass writes the new `owner/name` there and keeps every other character.
A scope of the delivery reconcile's progress matches where it holds the old name as a token.
The transaction of each line takes the pass's one advisory lock (`repoRenameLockNamespace`, `0`) and a five-second `lock_timeout`, so two processes that boot at once take turns on each line, and the second finds nothing left to write.
Where the new name gives a row the key of another row, the row under the new name stays, and the pass deletes the row under the old name and logs it at WARN with its table and key.
For pending window attributions, the pass instead keeps one entry with the earlier due time and a new generation.
This prevents a read that began before the rename from settling the combined entry.
The lines of `delivery_pull_requests` and `delivery_runs` move each row to the new name as a copy, in one statement for every pair that is the line's first to log a delivery change: a row a webhook write stores under the new name while the line runs is then a collision like any other, and the line waits for that write before it takes the change log's lock, so the two neither deadlock nor fail on the duplicate key.
The lines of `delivery_pull_requests`, `delivery_runs` and `delivery_settings` write only the rows they locked when they began, and the lines of `delivery_pull_requests` and `delivery_runs` the copies they make of those rows under the new name: a row another writer, such as the release before during a roll, stores naming an old name after those locks stays as it is, a run with its jobs, among the rows left that the pass counts below, and the next boot rewrites it.
The pass logs each field it writes at INFO with `field`, `from`, `to` and `rows`, and each line that fails at ERROR with its field, and it then goes on to the next line.
Except for that fold, it writes no other column, including `updated_at`.
It appends no event.
It never writes `repo_projects`, the event log, or the text of documents, comments, asks and messages, which keep their words.
Nor does it write `spec_check_results`: each row records one CI run with its repository as the run's results token named it, which the row's in-toto statement holds too, nothing updates or deletes a row, and no read selects or compares by that column.
Nor does it write `pull_request_texts.head_repo` or `.cited_issues`: no statement of the server writes a texts row, and the table's trigger `pull_request_texts_keys` sets `cited_issues` from the row's body again at each insert and update, so a write of that column would not hold.
It does write `spec_check_run_reads.repository`, the record of Dispatch's own read of a CI-results run, since the repository is part of the record's key: a read recorded under the old name is the read of the run that GitHub lists under the new one, and left behind, the run would be read again and its results written twice.
After its writes it counts the rows of those fields that still name an old name.
It also counts them before its writes, and where that count finds none, it runs no line.
A failure of that first count is not a failure of the pass, which then runs every line.
Every boot logs one summary line, `dispatch: rewrote renamed repositories' old names`, with `pairs`, `rows`, `deleted`, `failures` and `left`:
at INFO when `failures` and `left` are `0`, and at ERROR otherwise, with `left=unknown` where nothing counted the rows.
A failure, a time-out included, does not stop the boot, and the next boot writes what is left.

From the same release on, every write of such a field stores the new name (`refs.Renames.Canonical` and `CanonicalURL`):
an issue's own repository and its external link URLs on a create and a patch, a project's default repository, the delivery settings' repositories, an architecture source's repository, and the issue URLs a pull request's body cites.
The attribution of pull requests, the results read, the writers of `pull_request_heads`, the issue reference read (`GET /api/v1/issues/resolve`) and the CI reconcile still read the pairs (`refs.Renames`, `refs.CanonicalRepoSQL`).
So a row that a failed pass left on an old name still attaches its pull requests.

Migration `20261105112616_pull_request_heads_repo_head` creates `pull_request_heads_repo_head` on `pull_request_heads (lower(repo), head_sha)`, the index behind the question the results read asks before it reads GitHub about a commit:
has any open or merged stored pull request this commit of this repository as its head, whatever issue it is attributed to (`delivery.HeadStoredAt`)?
A `before_merge` result whose commit heads no row attributed to the check's own issue is read through GitHub, which is how a result recorded before its pull request opened comes to stand at that head, and that read can repair nothing for a commit Dispatch already holds an open or merged pull request for:
the pull request's own events keep such a row current, the reconcile reads it whenever a write leaves it unread, and offers it once per rule version, so asking GitHub again from a read teaches nothing.
So the read asks this first, and a child's result on its parent's tab
— whose commit heads the child's own pull request, attributed to the child
— costs no GitHub call at all (`api/results_comparison.go`, `comparisonReader.readThroughHead`).
A closed-unmerged row counts for nothing there:
it is a basis for no result, no pass of Dispatch's reads it again, and a pull request closed at a commit does not stop another being opened from the same head, so counting one would leave every result at that commit standing at no basis for good.
The key is `lower(repo)` because that read compares the repository without case, as every other comparison of a repository does (`refs.CanonicalRepoSQL`):
a row written from a `pull_request` envelope carries GitHub's own spelling (`Acme/Widgets`) while the read is passed the lowercased spelling an issue's repository is stored in (`issues.repo`, or its project's `projects.default_repo`).
No index served that lookup: `pull_request_heads_issue_head` is keyed `(issue_key, head_sha)` and partial on `issue_key is not null`, which answers the heads of one issue and no lookup by repository and head commit, and the primary key is `(repo, number)`, so every results read of such a commit scanned the table.
`create index` takes `SHARE` on `pull_request_heads` while it builds, holding that table's writes for one read of a table that holds a row per pull request Dispatch has seen an event for;
the release before it neither reads nor writes the index, an index deciding a plan and never an answer, so it rolls beside this one.
Its census answers `0`.

Migrations `20261105145242_issues_search_spec` and `20261105145243_artifact_versions_issues_search_trigger` put an issue's primary document into the issue's own keyword vector ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)), as `0140` put it into the issue's embedding.
`20261105145242` creates `issue_search_vector(key, title, spec)`, the one definition of that vector — the key and the title at weight `A`, exactly what `0088` wrote, joined with the spec's lexemes at weight `C` — has the issues trigger build `search` with it, and re-indexes the issues whose primary document holds text.
It keeps `0087`'s bound over the joined vector, halving the spec's part until it fits, so no write fails because an issue's spec is large.
The re-index writes `search` directly rather than `0062`'s no-op write of the title, which would queue every issue for re-embedding through `0073`'s trigger;
a direct write of `search` is still seen by `20261101182522`'s `issues_search_term_queue`, which must count those vectors again.
It takes `issues` in `ROW EXCLUSIVE`, and `search_term_queue` through that trigger, and reads each issue's latest primary version under `ACCESS SHARE` through `0140`'s `issue_embedding_spec`, so it names neither `artifacts` nor `artifact_versions` and no deploy is refused over the size of the 5.2 GiB table.
Its census answers `0`: `search` is a derived column no application code writes, every row it rewrites keeps at weight `A` every lexeme its key and title gave, and an issue whose document holds no text is not written at all.
`20261105145243` adds the function and the `after insert` trigger on `artifact_versions` that re-indexes an issue when its primary document gains a version, with `0140`'s join to the primary artifact and `20261101182454`'s `when (new.markdown is not null)` guard.
A function and a trigger are its only two statements, which is what exempts it from the census's table-size limit, and the re-index is the other migration's for that reason: an update is not such a statement, and one in this file would cost the exemption and refuse every deploy carrying it.
It is applied second so that a version an older build writes between the two commits meets no function the database does not have yet; such a version does not re-index its issue, which the next write of that document does.
Its census answers `0`: the trigger runs only on versions written after it.

Migration `20261121060636_search_document_text` creates `search_document_text(markdown)`, the one definition of a document's search text: its ask blocks removed, then `search_text` ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
It replaces the bodies of `artifact_versions_search` and `20261105145242`'s `issue_search_vector`, which removed the ask blocks after `search_text`, so a block between two underscore runs joined them into one that the parser read in time quadratic in its length.
`create or replace` keeps each trigger bound to its function, so it takes no table lock, and the release before it still calls the functions it knows, whose answers keep their types.
It writes no row.
The two orders give a different text only where text the ask-block pattern matches has an underscore run's character on each side of it, which a real ask block, on a line of its own, never has: only `:::ask{…}:::` written inside a run, in a paragraph or a code block, is indexed differently.
Where the parser reads the joined run as words, as it reads `a_a_…`, both texts give the same vector; where it reads the run as one host name, email address, path or URL, the vector differs in that run's lexemes and in the positions of the words after it, and such a row keeps its vector until its document's next version.
While the release before this one still serves, its related-item check and duplicate check build that text in the old order, so for such a text they compare with a vector built in the other order.
Its census answers `0`.

Migration `20261124011834_search_coverage_counts` creates the counts `GET /api/v1/search/coverage` reads and the triggers that keep them in each write's own transaction ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
`search_coverage_counts` is the folded base, one row per class (`kind`, `model`, `matched`, `dead`) with how many items it holds;
`search_coverage_deltas` holds one row per class a write statement moved, which the counts loop folds into the base, with `autovacuum_vacuum_scale_factor = 0` and `autovacuum_vacuum_threshold = 10000`, since each fold leaves every row it folds dead while the table's live rows stay near zero;
`search_coverage_issues` holds each issue's row of the report, with two partial indexes the route reads the oldest lacking issue from;
and `search_coverage_filled` holds the one row a fill inserts when it ends, which the migration does not insert, so the counts are not filled until a fill of this release has ended.
The triggers are ordinary ones, since the census admits no `enable always trigger`, so a write under `session_replication_role = replica` fires none of them and the next recount follows it.
On `embeddings` three statement triggers, after insert, update and delete, write one delta row per window class a statement moved and refresh the state row of each issue whose row the statement wrote, an update only where it changed `embedding is null`, `embedded_hash`, `model`, `dead` or `pending_since`, so the queue's claims, which move `next_attempt_at` alone, refresh nothing;
`components`, `artifact_versions`, `check_results` and `handoffs` each carry two statement triggers, after insert and after delete;
row triggers on `issues`, `artifacts` and `artifact_versions` refresh the state row of the issue a write concerns, and one on `search_coverage_issues` writes the delta rows of an issue's class;
and each of the seven counted tables carries one trigger after truncate.
`create trigger` takes `SHARE ROW EXCLUSIVE` on its table, and the migration holds each lock to its commit
— reads are not held, writes of that table wait for the commit
— for as long as its catalog writes take, since it reads no row.
The functions, which lock no table, are created first, and the triggers then table by table in one fixed order, `issues`, `artifacts`, `artifact_versions`, `embeddings`, `components`, `check_results`, `handoffs`, then `search_coverage_issues`:
the order the server's own writes take them in (an issue's write, then its document's, then `0140`'s enqueue into `embeddings`), as `20261101182522` takes its five in one order.
The migration still holds each table's lock while it waits for the next, and a writer that takes two of these tables in another order closes a cycle with it.
So it sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout` (1 s by default):
against such a writer it gives up first (`55P03`, nothing applied), the writer finishes, and the runner applies it again, `pgmigrate.LockTimeoutAttempts` times, three, with doubling pauses (two seconds then four seconds), then at the next boot.
Production runs one replica under `Recreate` (`packages/envoy/infra/README.md`), so no writer of this server's own runs during the migration there;
the rule holds where two builds serve at once, where several processes run, and against a writer outside the server.
The cost is `20261101182522`'s: a holder that outlasts half a second on every attempt fails that boot, and so does an autovacuum of one of the seven tables that Postgres does not cancel for the runner's first lock, as for `0066`, and a retry is safe because the failed attempt's transaction rolled back.
Every statement is a `set`, a `create table` of a table that holds no row, a `create index` on such a table, a `create function` or a `create trigger`, which is what exempts the migration from the census's table-size limit (`internal/pgmigrate/exempt.go`) whatever the size of `embeddings` and `artifact_versions`;
its census answers `0`.
The release before it neither reads nor writes the new tables, and the triggers are the database's, so its writes keep the counts as well;
rolled back past it, the triggers stay and write delta rows that no process folds, a few for each write statement, until a release with the counts loop runs again.

Migrations `20261124011835_embeddings_window_unembedded_since` and `20261124011836_embeddings_window_embedded_since` create `embeddings_window_unembedded_since` on `embeddings (kind, dead, pending_since)` and `embeddings_window_embedded_since` on `embeddings (kind, dead, model, pending_since)`, and `20261124011837_drop_embeddings_window_embedded` and `20261124011838_drop_embeddings_window_unembedded` drop `20261118011208`'s `embeddings_window_embedded` and `20261118011258`'s `embeddings_window_unembedded` behind them.
The coverage route reads kept counts (`20261124011834`), and its oldest lacking age is no count:
it is the earliest `pending_since` of a window item neither current nor dead, which the route reads for each window kind as the first entry of `kind = k and not dead` in the unembedded half, and in the embedded half of `kind = k and not dead and model is null` and of `kind = k and not dead and model = m` for each model other than the identity's that the kind's counts name, one probe each, whatever the corpus holds.
Each new index's predicate is the old one's word for word, so the release before this one, whose coverage statement ORs the two predicates, reads the window rows through a BitmapOr of the two new indexes, and the drops land in the same release.
Each build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), and so is exempt from the census's size limit:
it takes `SHARE UPDATE EXCLUSIVE` on `embeddings`, which no read or write of the table waits on, for two passes over the table and a wait for every older snapshot between them.
On a synthetic corpus of production's size, on the builds Job `scripts/coverage-scale.sh` runs (2026-11-18), the old indexes took 7.5 to 10.6 s (unembedded) and 3.9 to 5.8 s (embedded) to build, and the new ones store more in each entry, so their builds write more;
under `Recreate` the old pod has stopped before the boot that builds them, so that time is downtime.
Each drop takes `ACCESS EXCLUSIVE` on `embeddings` for the instant it unlinks its index, inside the runner's transaction, and reads no row of the table, so the census admits it whatever the size of `embeddings` (`catalogOnlyDrop`).
Each sets `lock_timeout` to `120s` for its own transaction, for `20261120222733`'s reasons: a read of `embeddings` the stopped pod left can still run when the drop asks for its lock, and under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) a read that outlasts the runner's three attempts, each one lock timeout long with the pauses of two and four seconds between them, would make the boot exit and start again.
So each drop waits up to 120 s on each of `store.Migrate`'s 3 tries, and where two builds serve at once its queued lock holds off the earlier build's reads and writes of `embeddings` for as long as it waits.
The four censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `embeddings`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot;
while it is invalid, the probe reads that half's rows another way and answers the same age, more slowly.

Migration `20261130120654_search_records` creates the two tables of the search record ([Search](../../../../../docs/site/src/content/docs/dispatch/server/search.md)).
`search_records` holds one row for each search `runSearch` handles, which the search inserts once it has answered, in one statement on the server's background work, and which the maintenance sweep deletes 90 days after its `searched_at`;
its results are two parallel arrays of each result's kind and id in rank order, and `search_records_searched_at` on `(searched_at, id)` serves the read route's pages and the sweep's oldest-first delete.
`search_opened_hits` holds one row for each hit a person opened from a search in the command bar, at its rank, which the opened-hit route writes, the read route reads by its search through `search_opened_hits_search`, and its search's delete deletes (`on delete cascade`).
It is a new-table migration: the release before it neither reads nor writes either table, so it serves beside this one while the release rolls, its searches storing no record and its answers carrying no `search_id`, and its census answers `0`.

Migration `0009_project_artifacts` deletes malformed derived artifact references, reports their count, and re-derives them from source text on the next write.
It aborts server boot before a migration record or schema change only when an existing artifact has no owning issue.
On success it backfills each artifact's project and generated `ref_key`.

Migration `20261111210103_projects_default_assignee_not_null` fills every project's `default_assignee` and then makes the column not null, so the last step of the chain that decides who a question reaches — the person the ask was handed to, then the issue's assignee, then the project's default — always lands on a person (INFRA-3090).
`0116_project_default_assignee` added the column nullable and nothing ever filled it, so an ask on an unassigned issue of a project nobody had set a default on reached nobody's Inbox, which is the defect this change ends.
The fill reads two sources and takes the first that names somebody who has signed in:
the login holding most of that project's issues (`issues.project_key`, `issues.assignee`), a tie broken by the most recent issue among the tied logins (`issues.created_at`, then `issues.key`);
then the person who created the project, read from its `project.created` event (`events.actor`, the jsonb of `model.Actor`: the `id` of an actor of kind `user`, else any actor's `owner`).
Both sources are held to `people`, because a login no `people` row holds reaches nobody, which is the defect itself, so a stale assignee is passed over rather than stored.
A project an agent session created with the shared bearer names nobody in its event (`api/projects_test.go`, `TestASessionBearerCreatesAProject`), so it is filled from its issues or not at all.
A project neither source names stops the migration with its key in the message, raised from a `DO` block, since a `select` cannot raise.
It locks `projects` alone, in `ACCESS EXCLUSIVE`, taken before the fill reads anything and held to commit, so no project created between the fill and the `ALTER` escapes with a null default;
`issues`, `events` and `people` are read under `ACCESS SHARE`, which no write waits behind, so the census's one-gigabyte table limit reaches none of them.
Its census counts the projects naming no default, which is every project the fill writes, so it refuses the deploy of a database nobody has filled.
That is the point of it: run the fill on the release still serving, which is the migration's own two statements, and then take the census again, so that whoever deploys types no login at all.

```sql
-- 1. The login holding most of the project's issues, the most recent issue breaking a tie.
with assigned as (
	select i.project_key, i.assignee, i.created_at, i.key
	from issues i
	join people p on p.email = i.assignee
), counted as (
	select project_key, assignee, count(*) as held
	from assigned
	group by project_key, assignee
), majority as (
	select distinct on (a.project_key) a.project_key, a.assignee
	from assigned a
	join counted c on c.project_key = a.project_key and c.assignee = a.assignee
	order by a.project_key, c.held desc, a.created_at desc, a.key desc
)
update projects p
set default_assignee = m.assignee
from majority m
where p.key = m.project_key and p.default_assignee is null;

-- 2. The person who created the project, where the first step named nobody.
update projects p
set default_assignee = creator.login
from (
	select distinct on (e.project_key)
		e.project_key,
		coalesce(
			case when e.actor->>'kind' = 'user' then lower(e.actor->>'id') end,
			lower(e.actor->>'owner')) as login
	from events e
	where e.type = 'project.created' and e.project_key is not null
	order by e.project_key, e.id
) creator
join people person on person.email = creator.login
where p.key = creator.project_key and p.default_assignee is null;
```

A project left with no default after both statements is one to name a person on by hand, `PUT /api/v1/projects/<key>/default-assignee` with `{"assignee": "<the person's email>"}`, which this release still serves.
Reaching the migration with one left stops it, and its refusal names the repair that works from there: nothing is serving by then, so it is `update projects set default_assignee = '<the person''s email>' where key = '<KEY>';` on the database itself.

**`20261111210103` is a stop-the-world migration: deploy it with no server of the earlier release running.**
The narrowing shipped in the same release as the fill (`legion-envoy-v30.11.0`), where the rule above splits a narrowing across two releases, because the deployment then ran one replica under a Kubernetes Deployment's `strategy: Recreate` (`packages/envoy/infra/README.md`):
no server of the earlier release served while the migration ran, and the release that boots over it names a default on every project it creates.
That held under the `Recreate` rollout of that release; production now runs two replicas under `strategy: RollingUpdate`, which overlaps the old and the new pods, so a deployment still on a release before `20261111210103` stops every server of the old release before it starts this one (Database migrations, above).
An older release started over the new schema creates a project with no default, which the column now refuses (`23502`), so that create answers `500`;
recover a failed deploy forward, as `0113` and `0117` require.

Above one replica, unless `replaceUnderHold` is set, a migration runs while the build before it is still serving.
The app Deployment of `envoy-infra:gcp:Dispatch` rolls above one replica unless `replaceUnderHold` is set (`packages/envoy/infra/README.md`), so from the start of a rollout until the last pod of the previous release is gone
— and again for as long as a rollback lasts — the previous image's queries run against the new schema.
A migration may therefore only add: a table, an index, a trigger, a column that is nullable or defaulted, a constraint added `not valid`.
In the same release as the code that depends on it, it may not drop or rename a column or a table, change a column's type, or tighten a constraint the running build's queries would violate.
Each of those is split across two releases: the first makes the schema accept both shapes, and the second removes the old one once no pod serves it.

The census below does not cover this.
It reports locks, sizes and counts — what a migration would wait behind and how much it would rewrite
— not whether the previous build's queries still answer against the new schema;
that one-release gap is the author's to reason about, and the two-build test (Two builds at once, above) boots the previous release on this tree's schema and drives it.
The [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`) also bites harder under a rolling update than under `Recreate`, which stops the previous pods before the new one boots:
while a deployment rolls, the old build's connections are still open and still holding locks on the tables the migration wants, so a migration that applies cleanly against an idle database can fail the new pod's boot.

### Pre-deploy census

`envoy-dispatch census` is run before a new image goes out, with the service's `DATABASE_URL` and under the service's own database credentials, and it is a gate:
a census that refuses stops the deploy before the service moves, and nothing accepts a refusal and rolls past it.
The `envoy-infra:gcp:Dispatch` component registers no census task, so a deployment runs it itself against its database before it updates the image:
as a Kubernetes Job from the new image, or by hand as the one-off pod in `packages/envoy/infra/README.md` ("The pods"), which runs `census` and `versions` alike.

```bash
DATABASE_URL=postgres://... envoy-dispatch census
```

The census is one `repeatable read, read only` transaction over the migrations this binary carries that the database has not applied:
every migration whose version `schema_migrations` does not record, the rule the runner applies them by (a database without that table records none, so everything is pending).
For each it prints the tables the migration locks above ACCESS SHARE (`pgmigrate.CensusTables`), with each table's total size, its row count and the sessions holding locks on it;
the transactions open longer than a minute anywhere in the database, and those whose age it cannot see (another role's without `pg_read_all_stats`, any with `track_activities` off, or a WAL sender's), which it tells from a session in no transaction by the virtual transaction id every transaction locks;
and the count the migration's own census answers.
Postgres reads `pg_stat_activity` once per transaction and serves that copy until the transaction ends, while `pg_locks` is read anew each time, so before each read of lock holders and of long transactions the census discards that copy (`pg_stat_clear_snapshot()`), and it measures a transaction's age at that read (`clock_timestamp()`), not at its own start.
The transaction gives `session_authorization`, `role` and `search_path` the values that `reset` gives them, as the runner does for each migration ("Database migrations" above), so a name resolves for the census as it resolves for the runner.
Those tables are:

- the ones its statements name (`pgmigrate.TouchedTables`:
  the targets of `alter table`, `create index … on`, `drop table`, `truncate`, `create trigger … on`, `drop trigger … on`, `update` with or without an alias, `delete from`, `insert into`, `lock table`, and a foreign key's `references`), read as Postgres's lexer reads the migration:
  not in its comments, its string literals or the body of a function it defines, and in a `DO` block's body, which it runs;

- the table behind each index it drops or alters;

- every table a foreign key reaches from a table whose rows it writes, or from a table it drops, read from `pg_constraint` when the census is taken, and from the `references` an earlier pending migration adds, which applies first at boot (in a `create table` or `alter table`, inside a `DO` block too, behind an `if not exists` over `pg_constraint` or not):
  a row inserted or updated (an upsert's `do update` included) is checked against the table its key references, a dropped table's own foreign keys go with it and take ACCESS EXCLUSIVE on each table they reference, and a row deleted, or one whose key an update changes, is checked against every table that references it or cascades into it, and on from there.
  The report prints such a table as `touches <table>
  through a foreign key with <table>`, and checks its holders and that it can be read, but neither counts its rows nor holds it to the size limit:
  the migration locks it to check or act on the rows that key connects, or, for a drop, only for the catalog change, reading no row.

A table a statement only reads (`insert … select from`, `create view … as`) is not listed: its ACCESS SHARE waits only behind an ACCESS EXCLUSIVE holder.
Each store's tests apply every migration in its declared execution mode and require that reading to be the tables a transactional migration locks above ACCESS SHARE (`pgmigratetest.CheckTouchedTablesAgainstLocks`); a concurrent build releases its table locks before the command-end event, so its actual index target is checked in the catalog there instead.
A migration written in a form the patterns do not know (`reindex`, `cluster`, `create policy … on`, `merge into`) fails the audit and needs a pattern.
They apply the real set to an empty database, where a foreign key locks nothing, since it locks only the rows it checks or cascades into;
the audit's own tests seed rows to hold the foreign-key reading to the locks it predicts.
A table only a `DO` block's body names is not held to the other half, a table read that the migration never locks:
the block can branch on rows the empty database does not hold (`if exists (select 1 from things) then update others …`).
The census checks such a table all the same.
A fresh database, one that records no version and holds no table, has no row a migration could refuse and no session to wait on:
the census prints `census: fresh database, nothing to check` and passes, so a new stack's first deploy takes the census like every later one.
It refuses:

- a migration whose census answers non-zero, naming the migration, the count and the census file;

- a table a migration names above 1 GiB (`pgmigrate.CensusTableLimit`, table, indexes and TOAST), whose rows it then does not count:
  a migration that locks a table that size needs another shape (`CONCURRENTLY`, batches).
  A migration is exempt when the census admits every one of its statements, as Postgres's own parser reads them (libpg_query, run in pure Go by `github.com/wasilibs/go-pgquery`).
  The census admits a statement of the kinds below (`catalogOnlyStatements` in `internal/pgmigrate/exempt.go`), under the rules of its item:
  each changes only the catalog or the transaction's own settings, or takes a lock, and reads no existing row of the table, so the time it holds its lock does not grow with the table.

  - `create function` (or procedure) in `plpgsql` or `sql`, or with an SQL-standard body (`begin atomic`, `return`), which is `sql`:
    Postgres writes `pg_proc`, and the language's validator checks the body without reading a row.
    The census does not admit a function in another language, since creating a C function loads its library, which can run any code.

  - `create trigger`, of any form:
    Postgres writes `pg_trigger`, and the trigger runs only on later writes, never on the rows already there.

  - `drop trigger`, `drop function`, `drop index` and `drop table`, with `restrict`, which is the default:
    Postgres deletes the catalog rows of the object, and the files of a dropped index or table, and it reads no row.
    The census does not admit a drop with `cascade`, since what it drops besides the object it names is not in the statement the census reads.
    It does not admit a drop of anything else (a view, a schema, a procedure) either.

  - `set` and `reset` of a run-time parameter, local or session, `set role` included:
    a setting takes no lock, reads no row and names no table, so a migration that bounds its own lock wait with `set local lock_timeout` keeps the exemption its other statements earn.
    Only a `set` or `reset` of `lock_timeout` or `statement_timeout` keeps the catalog reads on.
    Every other `set` or `reset`, and a `reset all`, stops them (below): a `set local` for its own migration alone, and any other for its own migration and every later one.

  - `alter table`, of a table, when the census admits each of its subcommands (`catalogOnlyAlterTable`):
    `drop constraint` and `drop column` without `cascade`, `add constraint … check … not valid`, `add constraint … foreign key … not valid`, `add column` under the rules of the next item, `alter column … set default` of any expression, `alter column … drop default`, `alter column … drop not null` and `alter column … drop expression`.
    None of them reads an existing row.
    Postgres deletes the catalog rows of a dropped constraint, and its index with them.
    It marks a dropped column as dropped in `pg_attribute`, and each row keeps the column's bytes until the next write of that row.
    It tests a `not valid` constraint on no existing row, of the table or of the table a foreign key references.
    `set default` and `drop default` change only what later inserts write, `drop not null` checks no row, and `drop expression` keeps the values a stored generated column holds.
    The census admits no other subcommand: `set not null` scans the table for nulls, `alter column … type` rewrites it, and `validate constraint` and a validated `add constraint` scan it.
    It does not admit `alter view`, `alter materialized view`, `alter index`, `alter sequence`, `alter foreign table` or `alter type … add attribute`, which Postgres parses as an `alter table` too.
    Each admitted subcommand still takes ACCESS EXCLUSIVE briefly under the runner's `lock_timeout`: the exemption removes a size refusal, not the lock bound.

  - `add column`, in such an `alter table`, of a column whose types and default the census admits (`catalogOnlyColumn`):
    Postgres then writes only the catalog, whatever the type, and stores a non-null default as the value every existing row reads.
    The column may carry `collate`, `storage` and `compression`, since each changes only what the catalog says of the column.
    The census judges every type the statement names, the column's type and the type its default casts to, by the rules below (`admittedType`).
    It admits a base type, an enum, a range, a composite type made with `create type … as`, and an array of one of these.

    - The type name must have one or two parts, and the type must resolve in the database the census reads.
      The census reads the catalog before any pending migration applies, so a type or a function that an `add column` uses must ship in an earlier release than the column.
      The census does not find one that an earlier pending migration creates, and then it does not admit the column.

    - A type name of one part must not be one of the six serial names (`smallserial`, `serial2`, `serial`, `serial4`, `bigserial`, `serial8`), in the column or in a cast, whatever type of that name exists.
      Postgres gives a column of such a name a sequence and a `nextval` default, which rewrites the table.
      Postgres resolves the name in a cast as it resolves any other type name, so the rule refuses more casts than it must, and no default a migration ships casts to one.
      The census also refuses an array of one of these names, in the column or in a cast.

    - The type must not be a domain, with constraints or without.
      Postgres rewrites the table for a domain with constraints, and the census reads only the type's kind (`typtype`) to refuse every domain.

    - The type must not be the row type of a table, a view or another relation.
      A pending `drop table` or `drop view` does not stop the catalog reads, and after it the same name can resolve to a type in a later schema of the `search_path`, which the census did not read.
      That type can be a domain with a constraint, or a type whose cast from the default calls a volatile function.

    - When the type is an array, its element type must not be a domain or the row type of a relation either.
      The drop can change what the element type resolves to in the same way, and the census refuses an array of a domain as it refuses the domain.

    A default, when the column has one, must be one of these four kinds:

    - a constant (a number, a string, a bit string, a boolean or `null`), or an `array[…]` of constants that holds no other array.

    - a cast of one of those to a type that the census admits by the rules above, such as `'x'::text` or `'x'::varchar(5)`.

    - a SQL value function, such as `current_timestamp`, `current_date` or `current_user`.

    - a call with no argument, written `f()` or `pg_catalog.f()`, of a `pg_catalog` function that is no aggregate, no window function and no set-returning function, and that the catalog marks stable or immutable, such as `now()` (`admittedCall`).
      The census judges `pg_catalog.f()` by the function in `pg_catalog` alone, since Postgres searches only that schema for a qualified name.
      It admits `f()` only when `pg_catalog` is the first schema of the census's `search_path` other than the temporary schema, and no function outside `pg_catalog` has the name, in any schema.
      Postgres's call resolution also takes a function whose arguments all have defaults, and of two candidates in different schemas the one in the earlier schema of the `search_path` wins.
      So `s1.now(a int default 0)` takes the call `now()` when `s1` comes before `pg_catalog`, and a pending `create function` can create such a function, which the census does not see.
      With `pg_catalog` first, the function of `pg_catalog` wins over the function of every other schema, a function that a pending migration creates included.
      Postgres never searches the temporary schema for a function.
      The rule about the name also covers a runner whose `search_path` is not the census's, for every function that exists when the census runs.

    The census admits no other default.
    A volatile function (`gen_random_uuid()`, `clock_timestamp()`) makes Postgres rewrite the table to give each row a value of its own, and a function of another schema can read any table while Postgres holds ACCESS EXCLUSIVE.
    The census does not admit an operator (`1 + 1`), a column reference, a subquery, or a cast of a cast or of a function either.
    Postgres can put a cast of its own between the default and the column (`int8(int4)` puts `0` into a `bigint`), and a volatile cast function makes it rewrite the table.
    So the census does not admit a column with a default when a cast to the column's type, to the default's cast type or to the element type of either calls a volatile function, which no cast of a stock PostgreSQL 18 does.
    The census admits `not null` only beside an admitted default that is not a null constant, cast or not, since Postgres scans the table for nulls when the default gives the column no value.
    A `pg_catalog` function that returns null at run time (`inet_client_addr()`) passes the census, and Postgres then fails on the first row and the migration rolls back: a failed deploy, not a long lock.
    The census admits `references`, with its `deferrable` and `initially` clauses, only on a column with no `default` clause at all, not even `default null`, since Postgres checks the key against every row when the column has one.
    The census admits no other column constraint and no explicit `null`: `check` scans the table, `unique` and `primary key` build an index over its rows, and an identity or a stored generated column rewrites it.

  - `rename column` (`alter table … rename column`), of a table:
    Postgres rewrites the column's `pg_attribute` row, and no row of the table holds a column's name.
    The census admits no other rename, a table, an index or a constraint rename among them.
    It reads every pending migration against the database as it stands before any of them applies, and it finds a table or an index by its name.
    So when a later pending migration names a renamed table or index, the census finds nothing under the new name and reads neither its size nor its lock holders: the later migration escapes the census.
    A constraint rename counts, because Postgres renames the index of a primary key, a unique constraint or an exclusion constraint with it.

  - `create table`, without `inherits`, `partition of` or `as`:
    the new table holds no row, so Postgres reads no existing row to create it with its columns, its constraints, its `like` clauses and its references to existing tables.
    Postgres checks no foreign key of the new table, and it locks the table a key references without reading it.
    `inherits` and `partition of` join the new table to an existing one, so the census does not admit them.
    `create table … as`, `select … into` and `create materialized view` fill a table with the rows their query reads, and the census does not admit them either.

  - `create index`, on a table that an earlier `create table` of the same migration creates without `if not exists`, named exactly as that `create table` names it, when that name resolves to no relation in the database the census reads:
    the build reads the rows of that table, and the new table has none.
    The name must resolve to no relation before the migration, so that it can resolve to nothing but the new table.
    The census does not admit an index on any other table, nor one on the table of a `create table if not exists`, since the build reads the rows of a table that already exists.
    `create index concurrently` has an exception of its own (below).

  - `create view` and `create or replace view`:
    Postgres writes the view's catalog rows and analyzes its query, which reads no row of the tables it names.
    The query runs only when a session reads the view.

  - `lock table`, in any mode:
    it takes a lock and reads no row.
    The lock lasts to the end of the migration, and the census must admit every other statement of the migration too, so the time the migration holds the lock does not grow with the table either.
    The runner's `lock_timeout` bounds its wait, as it bounds the wait of every statement.

  The census reads the catalog of the database it judges, in its read-only transaction, for an added column's type, for the cast and the function of its default, and for whether the table of a created index is new.
  No other kind needs a catalog read to be admitted.
  The census reads no catalog to admit a statement of the migrations below, so it admits none of their added columns, `text` included, and none of their created indexes:

  - a migration that sets or resets any setting other than `lock_timeout` and `statement_timeout`, `set local` included, or runs `reset all`.
    A setting can make the migration's names resolve to other objects than the census's names do, as `search_path`, `role` and `session_authorization` can, since the default `search_path` starts with `"$user"`.
    A setting can also change how Postgres reads a migration's text, as `standard_conforming_strings` can.
    The runner sets that setting and two others for each migration, and it gives `search_path`, `role` and `session_authorization` their `reset` values ("Database migrations" above), but the census cannot list every setting of either kind.
    So the census lists the two settings that it knows to do neither: `lock_timeout` and `statement_timeout`, which bound how long a statement waits or runs.
    The census compares the setting's name without regard to case, as Postgres does, so `set "Search_Path" = public` stops the reads and `set "Lock_Timeout" = '1s'` does not.

  - every migration after a pending migration that sets or resets such a setting for the session, without `local`, or runs `reset all`.
    Such a setting stays on the runner's connection after its migration's transaction ends, until the runner resets the connection's session before the connection goes back to its pool ("Database migrations" above).
    So no later migration meets the setting.
    The census still turns off the catalog reads of the later migrations, which only refuses more.
    At the start of each migration the runner sets `lock_timeout`, the three text settings and the three settings that resolve names, and no other setting.
    The census tells `lock_timeout` and `statement_timeout` from the other settings, because those two keep the reads on.
    It tells none of the other six settings that the runner sets from the rest, which only refuses more.
    A `set local` ends with its migration's transaction, so the later migrations still read the catalog.

  - a migration that holds a statement that is not on the list below, and every migration after it.
    The census reads the catalog as it stands before any pending migration applies.
    So the catalog that a later migration meets is the catalog the census reads only while each earlier statement leaves type and function names as they are.
    The list holds the statements that this repository's migrations write and that are known to leave these names as they are:

    - `insert`, `update`, `delete` and `select`, with a `with` or without, but not `select … into`, which creates a table and fills it as `create table … as` does.

    - `lock table`, `create trigger` and `create index`.

    - `create table` and `create view`, with or without `or replace`, when `pg_catalog` holds no type of the same name.
      The new row type can hide a type of the same name in a later schema of the `search_path`.
      But no cast targets the new row type, and it is not a domain, so Postgres adds a column of that type in the catalog alone.
      A `create table int4` stops the reads all the same: the census reads a later column of type `int4` as the `pg_catalog` type, and under a `search_path` that lists `pg_catalog` after the new table's schema, Postgres reads it as the new row type.

    - `alter table` of a table, and `alter index` other than a rename, when no subcommand has `cascade`.
      A `drop column … cascade` or a `drop constraint … cascade` can drop objects that the statement does not name.

    - `rename column` of a table, which renames no type.

    - `drop index`, `drop trigger`, `drop function`, `drop table` and `drop view`, with `restrict`, which is the default.
      Without `cascade`, Postgres does not drop a function that a cast calls, or a table or a view whose row type a cast or a function names.

    - `create function` and `create procedure` in `plpgsql` or `sql`, with or without `or replace`, when `pg_catalog` holds no function of the same name and no cast calls a function of that name.
      The census matches the name in any schema.
      The census admits a default that calls a `pg_catalog` function such as `now()`, and it reads that function in the catalog as the catalog is before the pending migrations.
      A function of the same name that a pending migration creates in another schema can take the call.
      A `create or replace function pg_catalog.now()` can make `now()` volatile, and on PostgreSQL 18.6 Postgres then rewrote the table for a later added column whose default calls `now()`.
      A volatile cast function makes Postgres rewrite the table for an added column with a default.

    - `set` and `reset` of `lock_timeout` and `statement_timeout`.
      A `set` or `reset` of any other setting stops the reads as the two items above say, so a `set local` stops them for its own migration alone.

    A statement on the list stops the reads all the same when it names a relation of `pg_catalog`, or a relation whose rules read one, or when it calls `set_config`.
    The census reads the whole statement for these: a `from`, a `join` or a `with`, the table that an `insert`, `update`, `delete` or `merge` writes, the table of a `lock`, a `create index` or a `create trigger`, a `references`, a `like` or an `inherits`, an expression such as a column's default, and an SQL-standard function body.
    The census counts a view over a `pg_catalog` relation, such as a view over `pg_proc` or a view of `information_schema`, and a table with a rule that reads one, as a relation of `pg_catalog`, through views over views to any depth.
    A write to `pg_proc` or `pg_cast`, by a superuser or through such a view, can make a cast's function volatile or add a cast, and an update of `pg_settings` changes a setting.
    The census reads the catalog as it was before the write, and it does not tell a read of such a relation from a write.
    A statement that names such a relation also takes the exemption from every later migration (below).
    A call of `set_config` changes a setting as a `set` does, `search_path` included.
    A view's query or a rule that calls `set_config`, of a relation that the statement names, stops the reads too, through views over views to any depth.
    A `select` of a view runs the view's query, and an `insert`, `update` or `delete` runs the rules of its table.
    The census counts every rule of such a relation, whatever the statement does, which only refuses more.

    Every other statement stops the reads, for its own migration and for every later one, and it also takes the exemption from every later migration (below).
    A `do` block, a `call`, an `alter function`, an `alter role … set` and an `alter database … set` stop them.
    So do `create table … as`, `select … into`, `create materialized view`, a drop with `cascade` and a function in another language.
    So do `create event trigger` and `alter event trigger`.
    So does every statement that creates, alters, renames or drops a type, a domain, a cast, a schema, an extension or a role.
    A rename of a table, a view, a materialized view or a foreign table stops the reads for every later migration, because the relation's row type keeps the casts that target it under its new name.
    After such a rename, a later migration's type name can resolve to that row type in an earlier schema of the `search_path`, through a cast that the census did not read.
    `create table`, `create view`, `drop table` and `drop view` do not stop the reads, because they are on the list.
    The census lists the statements that keep the reads on, and not the statements that stop them.
    A statement that a list of the second kind misses admits a column that Postgres rewrites the table for.
    A statement that this list misses only costs the later migrations their catalog reads and their exemption, which is a refusal.

  - every migration after a pending migration that does not parse in the census's Postgres 17 grammar, since the census cannot see what such a migration changes.
    A migration can parse on the PostgreSQL 18 server and not in the census (a `virtual` generated column).
    Such a migration is not exempt itself either, and no later migration is exempt (below).

  The census reads every statement that a pending migration's text shows, whoever may run it, a superuser included.
  It also reads the query of every view and every rule of a relation that a statement names, for a relation of `pg_catalog` and for a call of `set_config`.
  It does not read the body of a function, whether a statement, a view's query or a rule calls it, and it does not read a trigger's body.
  Nor does it read the code of a column default, a check or a domain, which changes no later migration's names, and a later statement's only through a cast function ("Database migrations" above).
  The limit is the rest of what stored code does, such as create a type or enable an event trigger.

  A marked single non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS` has a separate size exception: its scans do not hold off ordinary writes, not because the build is catalog-only.
  The census still reports its table size, skips counting rows above the limit, and checks its holders and census as usual.
  Neither exception applies while an enabled event trigger on `ddl_command_start`, `ddl_command_end` or `sql_drop`, which every drop fires, carries no command tags or tags naming `CREATE FUNCTION`, `CREATE PROCEDURE`, `CREATE TRIGGER`, `DROP FUNCTION`, `DROP TRIGGER`, `DROP INDEX`, `ALTER TABLE`, `CREATE INDEX`, `CREATE TABLE`, `CREATE VIEW` or `DROP TABLE`, since it runs code of its own, and the size refusal then names it.
  A `rename column` fires its event triggers under the tag `ALTER TABLE`, and `lock table`, `set` and `reset` fire no event trigger.
  A trigger whose tags name none of those commands counts for nothing.
  The census reads those event triggers once for the whole database, so an enabled one that counts takes the exemption from every migration, a migration holding no drop included, which is the side that refuses rather than the side that applies.
  A pending migration takes both exceptions from every later pending migration, and the size refusal names that migration and says why, when it holds a statement that can create or enable an event trigger that the census does not see, or when it does not parse:

  - `create event trigger` and `alter event trigger`, whatever the trigger's tags.

  - a statement that names a relation of `pg_catalog`, or a relation whose rules read one, as the list of statements that keep the catalog reads on counts them (above), whether the statement is on that list or not.
    An `update pg_catalog.pg_event_trigger set evtenabled = 'O'` enables a disabled event trigger, as `alter event trigger … enable` does, and an `update` of a view over `pg_event_trigger` does the same.
    For each relation name that a statement gives, the census reads every relation of that name in every schema, whatever schema the name gives and whatever the `search_path` is.
    It makes this read in its own transaction, whether or not it reads the catalog for the migration.
    A pending `set` of `search_path`, a `drop table`, a `drop view`, a rename or a `set schema` can change which relation the name finds, and the census reads the catalog before any of them applies.
    So a statement that names a table counts when a view over a `pg_catalog` relation in another schema has the table's name, as the view `information_schema.columns` has the name `columns`.
    A name that no relation has does not count, because the statement that creates the relation is judged itself.
    A statement on the list that stops the reads only because it creates a function, a table or a view whose name `pg_catalog` holds, or because it calls `set_config` itself or through a view or a rule, takes no exception away.
    A function that such a statement creates or replaces runs only when a statement calls it.

  - every statement of a kind that is not on the list of statements that keep the catalog reads on, such as a `do` block, a `call`, a `create extension`, an `alter extension` or a `create table … as`.
    A `do` block and a `call` run code that the census does not read.
    The script of an extension can create an event trigger, as the scripts of pg_graphql and Citus do.
    A `set` or a `reset` of any setting takes no exception away: a setting creates and enables no event trigger, and the census counts every event trigger that is not disabled.

  - a migration that does not parse, since the census cannot see whether it creates an event trigger.

  The report still prints the table's size beside the limit and says why the migration is exempt, and its lock holders refuse it as they refuse any other.
  A trigger named only in a comment, a string literal or a function body exempts nothing, and one statement of any other kind beside it ends the exemption.

  - A table above the limit is also admitted, table by table, for bounded writes (`boundedWrites` in `internal/pgmigrate/bounded_writes.go`), when every statement of the migration that touches it, as the census reads touches, is one of these, as Postgres's own parser reads it:

    - an `insert` into the table of a `values` list of at most 1,000 rows (`pgmigrate.BoundedWriteRows`), each value a literal, with no `with`, `returning` or `overriding`, and with no `on conflict` or with `on conflict … do nothing`, under any conflict target or none.
      A conflict target only names the index Postgres checks, and Postgres evaluates none of it on a row, so a target of index expressions with a predicate (`on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted) where to_kind = 'value' and source_event <> 0 do nothing`) counts as no target does.

    - an `update` of the table, under its name or an alias, with no `with`, `from` or `returning`, that sets columns to literals and names at most 1,000 rows by its primary key, in a `where` clause of `pk = v`, `pk in (v, …)`, `(pk1, pk2) in ((v, v), …)` or `pk1 = v and pk2 = v`, which names each column of the key once and nothing else.
      It sets no column of the primary key and no column a foreign key references, since a change of such a key checks the table that references it.
      Each key value is a string constant or `null`, which takes the column's type, an integer constant for a `smallint`, `integer` or `bigint` column, or a cast to the column's own type: a comparison Postgres searches the key's index by, where `seq = 1.5` casts a `bigint` column to `numeric` and scans the table.

  - A literal is what Postgres stores as an added column's default without a rewrite, and none of them reads a table: a constant (a negative number and `null` among them), an `array[…]` of constants, a cast of one of those to a type the census admits for a column (`'{"a":1}'::jsonb`), a SQL value function (`current_timestamp`), or a call of no argument of a stable or immutable `pg_catalog` function under the rules for a default (`now()`).
    A cast and a call need the catalog reads, so a migration without them has only the others.
    An operator, a subquery, a call with arguments (`jsonb_build_object(…)`), a function outside `pg_catalog` and a column reference are not literals, and neither is `default`, since the census does not read the default it stands for.
    Such a write takes ROW EXCLUSIVE, which holds off no read and no write of another row, and reads and writes only the rows it names, so its time grows with its rows and not with the table:
    on this pod's PostgreSQL 18.6, over `graph_tuples` at 3,000,000 rows and 1.2 GiB, an insert of 1,000 literal rows took 63 to 194 ms and an update of 1,000 rows by `seq` 170 to 344 ms, where 10,000 took 1.0 s and 2.9 s (`pgmigrate.BoundedWriteRows` holds the measurement).

  - The table is held to more, since each of these makes a write of one row able to read the whole table:
    no rule (`pg_rewrite`), no row-level security (`relrowsecurity`), and, for an `update` without `only`, no child table.
    The census reads the table's keys, rules and triggers as they stand before any pending migration applies, so no earlier pending migration may touch the table with more than bounded writes, and neither the migration nor an earlier pending one may hold a statement whose effect the census cannot read, the ones that take the exceptions above from every later migration.
    Nor may the migration hold a statement after which its names can resolve to another table, a `set` of any setting but `lock_timeout` and `statement_timeout` among them.
    Three kinds of earlier pending migration do not count as touching the table with more than bounded writes, since none changes what the census judges those writes by:
    a single non-unique `create index concurrently` of the table;
    a migration exempt above as catalog-only that only adds columns to the table, each nullable with no default and no constraint (`alter table t add column c text`);
    and a migration exempt above as catalog-only that names the table only as the table its foreign keys reference, each by columns of the table's primary key (`alter table other add constraint other_t foreign key (t_id) references t (id) not valid`).
    An index adds no key, rule, row-level security, child table or trigger, a column with nothing on it is in no key and no foreign key references it, an update may not set a primary-key column anyway, and the triggers Postgres makes for a foreign key are internal ones, which the census leaves out of the table's triggers.
    A column with a default still counts, since an insert that leaves the column out runs its default for each row, and so does a key to a column outside the primary key, since an update may set such a column.
    The census reads the primary key in the catalog, so a migration that has no catalog reads still counts for every table its keys reference.
    An enabled trigger of the table, and the default of a column an insert leaves out, run for each row written, and the census reads neither, as it reads no function's body.
    A column default does not refuse, but an enabled trigger can read any table, so the admission is refused while the table has one that is not on the census's reviewed list (`reviewedTriggers`), whose entry says why its body is bounded; an admitted table's report prints the number of statements, the bound and the table's enabled triggers.
    The list holds `graph_nodes`' two triggers, `graph_nodes_block_schema_written` and `graph_nodes_block_schema_removed` (migration `20261109051232`): each runs `block_schema_changed`, which reads no table and sends one `dispatch_block_schema` notification, one per transaction however many rows it writes.
    An enabled event trigger does not take the admission away either, since an `insert` and an `update` fire none.
    A migration that writes rows of such a table any other way is refused with what is not bounded (`…, and lock table is not one`, `…, and an insert of 1,001 rows, above the 1,000 a bounded write may hold, is not one`), and one that writes none of its rows and is not exempt above is refused on the size alone;

- a session holding a lock on a touched table whose transaction has been open at least a minute (`pgmigrate.CensusLongTransaction`):
  the migration would give up on that lock during the rollout;

- a session holding a lock on a touched table whose transaction's age the census cannot see.
  `pg_stat_activity` shows another role's `xact_start` and `state` only to a superuser, a member of that role or a member of `pg_read_all_stats`, so without that grant every holder of another role (an operator's session, a dump) refuses, since the census cannot tell it is young, and the refusal names the grant;
  granting the census's role `pg_read_all_stats` lets it read the age of a holder of another role, and then it judges such a holder as it judges one of its own role, and the refusal never names the grant for a holder of the census's own role.
  A session with `track_activities` off shows its state as `disabled` and no `xact_start` to every role, so it refuses too, and the refusal says so.
  Postgres never shows a WAL sender's `xact_start`, to any role, and a `replication=database` connection runs SQL, so it can hold a lock in a transaction of any age:
  a holder that shows no `xact_start` and a state other than `idle` refuses, of the census's own role too, and the refusal names its state.
  Only an `idle` holder with no `xact_start` passes:
  `pg_stat_activity` read it between transactions, in the query that read its lock, so the transaction holding that lock began or ended within that query.
  A session caught at a statement's start or end reads `active` with no `xact_start` and refuses too, spuriously and only at that instant, so the census taken again passes it;

- an autovacuum worker holding a lock on a touched table, only when Postgres will not cancel it for the migration.
  Postgres cancels an autovacuum that holds a lock another session waits for once that session has waited `deadlock_timeout`, so an autovacuum passes at any age, with the grant or without (to a role without it, autovacuum is the holder that runs as no role), except an anti-wraparound vacuum, which Postgres does not cancel, or one on a server whose `deadlock_timeout` is not shorter than the lock timeout that waits on that table:
  for a transactional migration's first-locked tables (computed by the same function `pgmigrate.Exec` uses), the runner's `SHARE UPDATE EXCLUSIVE` first lock's bound (`pgmigrate.FirstLockTimeout`, two seconds), for a non-transactional migration, the five minutes its build and its drop wait under (`pgmigrate.IndexBuildLockTimeout`), and for tables the runner does not first-lock, the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) or the migration's own `SET LOCAL lock_timeout`, each read in a savepoint of the census's (a value Postgres refuses there refuses the migration).
  At the default one-second `deadlock_timeout`, a routine autovacuum on the first-locked tables of `0066` (`asks`, `comments`), `20261101182522_search_term_queue_triggers` (`asks`, `comments`, `issues`, `messages`, `document_search`) or `20261124011834_search_coverage_counts` (the seven tables it counts) is cancelled during the two-second first lock and does not refuse the deploy, nor does one on a non-transactional migration's table, which Postgres cancels within the build's five minutes, while an anti-wraparound autovacuum, a routine autovacuum on a table not first-locked, or a server with `deadlock_timeout` at or above two seconds refuses.
  Postgres marks a vacuum anti-wraparound when it launches it, in its activity, which only a role with `pg_read_all_stats` can read, and which Postgres records only with `track_activities` on;
  where the census cannot read it, it refuses every vacuum of a table past its freeze age (`age(relfrozenxid)` or the multixact age at its `autovacuum_freeze_max_age`), one launched before the table passed it included;

- a touched table the census cannot read within the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`), because another session holds a lock every read waits behind, or within the statement timeout (a minute, `pgmigrate.CensusStatementTimeout`), naming the holders;

- a census that fails or answers anything but one integer in one row;

- a database that records no version yet holds tables, on its first migration: the runner would apply every migration from `0001` over them.

Every refusal a lock holder causes (an old transaction, one whose age the census cannot see, an autovacuum Postgres will not cancel, a table it could not read) carries each such holder's diagnosis, read when the census refused, since the holder has usually gone by the time anyone looks:
its state, transaction start, `backend_xid`, wait event and query from `pg_stat_activity`, and every lock it holds or waits for from `pg_locks`.
Its query is printed with every literal, number and comment replaced (read with `standard_conforming_strings` on), so the values a query carries in those do not reach the report;
what Postgres hides from the census's role prints as `not visible`.
A diagnosis that cannot be read says so with its SQLSTATE, and the refusal stands as it is.
To read the same by hand for a session `<pid>`:

```sql
select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
	l.locktype, l.mode, l.granted, l.relation::regclass::text
from pg_stat_activity a left join pg_locks l on l.pid = a.pid
where a.pid = <pid>
order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode;
```

So a migration that changes values readers already had, whose census counts the rows it rewrites, cannot pass the census wherever such a row exists, and a release that must repair existing rows does so in code instead:
an idempotent pass at boot, and on the path that reads the rows, so a task of the earlier release still running during the roll cannot undo it.
The restoration of decided asks' wordings (`docs.Service.RestoreDecidedWordings`, Database migrations above) is one.
The repair of closed and reopened issues' asks (`api.RepairIssueAsks`, Database migrations above) is the exception:
it repairs at boot and then every 10 minutes (`api.IssueAskRepairInterval`), never on a read, because those rows are read by every issue, ask, Inbox and count route, and a read that repaired them would put a close's document writes on all of them.
During a roll a close or reopen by a process of the earlier release stays unconverged for at most one interval and one pass, and the Inbox, `GET /api/v1/asks/open` and the counts keep leaving out the open asks of a closed issue to cover that window.

A migration declares its census in `<version>_<name>.census.sql` beside it:
one `select` (or `with … select`) answering one integer, how many existing rows the migration would refuse (a validating constraint's violators) or rewrite.
Every migration from `censusRequiredFrom` (`internal/dispatch/store/store_test.go`, 56) on declares one, which from now on is every migration added:
a timestamped version is above every number.
one that cannot refuse or rewrite a row says so with `select 0` and a comment (`0054_message_delivery_acceptance.census.sql`;
`0053_asks_approval_kind_check.census.sql`, the check's own predicate negated, is the other shape).
A census is written against the schema just before its migration, and the store's tests run every shipped census at exactly that schema and require it to answer (`TestEveryShippedCensusAnswersAtTheSchemaBeforeItsMigration`).
A deployment takes every census before any migration of its release applies, so a census names only what exists before its release.
One that names a table or column the database does not have refuses, even behind an earlier pending migration that may be what creates it:
the census cannot tell that from a typo without applying that migration, which takes the very locks it measures.
A release whose census reads what an earlier migration of the same release creates, renames or gives a new type therefore refuses every deploy, until a release carrying the earlier migration without the later one deploys first.
The store's tests find such a pair before it ships (`TestEveryShippedCensusNamesTheNewMigrationsItReads`, `pgmigratetest.CheckCensusNamesTheMigrationsItReads`):
a census that reads a table, column, function or type a migration from `censusRequiredFrom` on creates, renames or, for a column, gives a new type names that migration in a comment saying it ships in an earlier release.
A rename or a new type keeps the catalog row, so the check compares every object's name, and every column's type, before and after each migration.
Where releases split is not in the repository, so the comment is the author's word;
when both would ship together, split the release, or write the census without what the earlier one makes, which for a new table or column holds no row at deploy (`select 0` with a comment).
The runner never runs a census.
Exit 0 passes, 1 refuses (every reason is in the report), 2 the census could not be taken (no `DATABASE_URL`, no connection, a `search_path` naming no schema that exists, where `current_schema()` is null and the runner can create nothing, a migration set `pgmigrate.Load` refuses).

**A census is production-executed code, reviewed like the migration beside it.**
It runs as the service's own database role.
The read-only transaction stops every write, and the census's statement is sent through the extended protocol whatever the connection string asks for, so it cannot carry a second statement (a `commit` of its own, then a write).
Read-only does not stop `pg_terminate_backend` (which, as that role, ends the service's own sessions), `pg_cancel_backend`, advisory locks (`pg_try_advisory_*` included) or `pg_sleep`, nor a function that runs a query given as text (`query_to_xml` and its kin, `ts_stat`, `ts_rewrite`):
`pgmigrate.Load` refuses a census naming any of them, bare or quoted and in any case, anywhere outside its comments and string literals, and refuses a Unicode escape (`U&"…"`, `U&'…'`) outright, since one can spell any name and no census needs it.
`Load` finds the comments and literals as Postgres 18's lexer does (nested comments, `E'…'` escapes, continued and dollar-quoted literals), and the census runs with `standard_conforming_strings` on, `backslash_quote` at `safe_encoding` and `client_encoding` at `UTF8`, the settings the runner applies each migration with, so Postgres reads its literals the same way.
Review is the control past that, since any non-zero integer a census answers is printed.

**What the report prints:** counts, sizes (in KiB, MiB and GiB, or in bytes where a size above the limit would round to the limit's figure), versions, file names, the names of the enabled triggers of a table admitted for bounded writes, and session metadata (pid, role, application name, state, transaction age as Postgres measured it, to the microsecond, the figure the minute's bound is compared with;
never query text, "not visible" for a field Postgres hides, and "autovacuum worker" for one).
For a census that fails, its file name and the SQLSTATE;
Postgres's own message only when the error points into the census's own text (a position, which a parse or analysis error carries), since then it quotes that text and its identifiers.
An error raised while the census runs carries none, and its message is never printed:
a data exception's quotes the row value that failed to cast, and a `reg*` cast's (`regclass`, `regtype`, `regproc`) quotes the row's text under a class-42 SQLSTATE;
the advice about an earlier migration creating a missing name is given only for a name the census's own text spells.
The census writes nothing.
An argument `envoy-dispatch` does not know is refused with exit 2, never served, so an image that predates a subcommand cannot boot and migrate when a deployment asks it for one.

### The node and tuple store census

`envoy-dispatch census --store` is the other census: the node and tuple store (`store/migrations/20261109013400_graph_store.up.sql`) held against the tables that project it (`20261109022248_graph_projections.up.sql`), rather than the pending migrations held against the database.
It reads `DATABASE_URL` like every other subcommand, migrates nothing, writes nothing, and keeps the same exit convention: 0 when nothing refuses, 1 when the report refuses, 2 when the census could not be taken.
It is one `repeatable read, read only` transaction on a connection of its own, so everything it reports is one snapshot.
It records the read sequence that snapshot saw, the highest `graph_tuples.seq` it holds, or 0 for a store that holds no tuple, as R29 of the parent change has a query, a census and an approval each record the read sequence they read.
It reads that sequence inside its own transaction, so the sequence names the commit every count it prints answers, and not the end of the log when the census finishes.
The summary line after the kinds prints it last, `census: store rows_checked=<rows> differences=<differences> read_seq=<seq>`, in plain digits where the counts carry thousands separators, since it is a position to hold against `graph_tuples.seq` and not a count.

For each projected kind it counts the nodes the store holds at any state but `gone` against the projection rows, in both directions, and reports each difference by its cause and by the row it was found at:
a row naming no node, a row naming a node the store does not hold, a row naming one the store holds `gone` — which is the separate assertion that no gone node holds a projection row — a row whose shared fields disagree with its node's, and a node no row projects, named with the state it is at (`a live node no row projects`).
A state a later release adds, such as `proposed`, is a node a row projects as one at `live` is, so a build of this release reads no difference for it during a roll or after a rollback.
The shared fields are digested rather than printed, and for the three projected kinds they include the tuples that answer the row, read as the store reads a current relation (the newest tuple per kind and far end, kept while it asserts), and not the node row alone:
a row that names its node is answered from the tuples by `graph_edges`, `refs.Edges` and `refs.BacklinkCounts`, so a missing or retracted tuple takes a link out of every read while each node row still stands.
A comment's `created_at`, `author`, the artifact its `anchor` names, the artifact its `artifact_id` names and the author `graphstore.AuthorOf` reads off `author` are held against its node's `made_at` and `made_by` and its current `anchored_to`, `owned_by` and `authored_by` tuples.
A block's document and the block its `parent_block_id` names, or the document where it names none, are held against its current `in_document` and `part_of` tuples.
A block that states no parent at all digests differently from one the document holds directly, which is how the census tells a block the index has not reached yet from a block at a document's top level.
The kinds are:

- `comment` against `comments`, `block` against `document_blocks` and `block_ref` against `block_refs`, the three kinds a table projects, whose counts the report prints.
  A `block_refs` row is one link out of a block and its node is that block's, so several rows share one node: that kind's node side is every live block node that states a link now other than its `in_document` and `part_of`, whether a row names it or not, and every row of a block is held, as the set of links that block's rows name, against every such link its node states now, so a link with no tuple, a tuple with no row and a link out of a block no `block_refs` row names are all read.
  A block whose address is past the store's address bound (`graphstore.MaxAddressBytes`, which `refs.MaxBlockNodeBytes` is), and a `block_refs` row whose far end is past it, are no node and no tuple of the store by design, and both sides leave those rows out.

- `person`, `session`, `role` and a role's page, which no table projects.
  Their row side is the actors and sessions the projected tables and the delivery records name: the people and sessions `comments.author` names as `graphstore.AuthorOf` reads an actor, the sessions `comment_deliveries` and `message_deliveries` recorded reaching, and the roles `comment_deliveries.target`, `messages.target` and `issues.route` address now, with one page per role.
  A role's row side also holds every role an event of the log ever addressed: the `route` of every `issue.created`, `issue.updated` and `issue.closed` event, the `target` of every `message.created` and `message.answered` event, and the `target` of each mention a `comment.created` event names.
  A node is history and never goes, so an issue routed to one role and then re-routed to another still owes the first its node and its page, and the census reads the route history the events hold rather than only the current route.
  The publisher writes a role's node and its page from those same fields of each event it publishes, whether or not it routed anything to the role: a route an agent's write sets, which wakes nobody, a targeted message's role, which no route reaches, and a role a comment mentions on an issue routed elsewhere.
  A session's row side also holds every session a `comment.delivery` receipt of the event log says the listener took an attempt to.
  The census reads each of these row sides once a run, in one statement, and binds the names into every statement that reads that kind's rows; `backfill-graph-store` reads the same definition for roles and for sessions.
  A session's own page is no part of this census.

  An address past the store's bound is no part of the store on purpose: a role name longer than the bound is no node and no page, a comment anchored to or owned by a document whose `ref_key` is longer states no such tuple, and a session named past it is no node either.
  The census leaves each such address out of both comparisons and counts it as a class of its own, reporting the count as `addresses_past_bound` on the kind's line rather than as a difference, in both directions.

- The project of every node: `issue`, `artifact`, `ask`, `message`, `comment` and `block`, the kinds whose node names the project a read of it is limited by (`graphstore.Node`'s `Project`), or, for an object no project owns, the parties it is between (`Parties`).
  Each row of those kinds is held to what its node must carry, by the rule its writer follows (`graphcensus.scopedRows`): an issue's project; a document's project, or its conversation's session for a conversation's file; an ask's and a comment's issue's project, else its document's, else that document's conversation; a message's issue's project, or, on no issue, the parties of its thread's root (`graphstore.ThreadParties`: who wrote the root, and the session it was sent to); a block's document's.
  It prints one line per kind, `census: project kind=<kind> rows=<n> missing=<n> gone=<n> differs=<n> unscoped=<n> orphaned=<n>`: a row whose node the store does not hold, a row whose node is gone (a node at any other state, a later release's `proposed` included, is there) or is another row's, a row whose node names another project or other parties than the row's, a row whose node names neither, and a node no row stands behind.
  A second line per kind, `census: project past_bound kind=<kind> addresses=<n>`, counts its rows whose address is past the store's bound - a document whose `ref_key` is, a block whose address is, a comment on such a document - which no writer projects; they are in no count of the first line and no finding, as the store lines' `addresses_past_bound=` are.
  `gone` and `orphaned` are read for an issue, a document, an ask and a message, whose rows only their own creates write and only a document's removal deletes; the store census above reads both directions for a comment and a block.
  A document the removal can take - one of an issue that is not its spec, plays no role and is a document - gives up its address to the next document of that issue and name, so a node there may be an earlier row's: the census reads the newest state statement a create, removal or backfill made as this row's only when the row's own `artifact.created` caused it, or when it is at the sentinel and the row has no such event; a later release's mark is passed over.
  Every release appends that event for such a document, so no shared time makes an earlier row's statement read as a later one's.
  Every other document keeps its address while the store holds it, and a node not `gone` is enough for it; not all of them record an `artifact.created` of their own (`issue.created` records a spec, and a conversation's upload appends no event).
  A removal made to take another shape of document must add it to `graphcensus.removableDocument` in the same change, which `TestEveryDocumentARemovalCanTakeIsReadByItsCreateEvent` holds.

  - This build's removal states the node gone as it deletes the row, and a build before this one writes no node, so during a roll or after a rollback each class can appear on a healthy database: `gone` is a document an earlier build created at an address this build's removal stated gone, which `backfill-graph-store` gives a live node, and `orphaned` is a document an earlier build removed after this build wrote its node, which this build's block-index tick states gone during the roll (`docs/block_index_roll.go`, `writeObjectNodesAnotherBuildWrote`); an orphaned node a delete outside the builds made has no in-band cure.

  - A build before this one writes a comment's node and a block's node with no project, and this build's block-index tick gives a node only to a comment whose row names none and marks no document whose blocks that build stated at the document's version, so a comment such a build writes during a roll or after a rollback, and a block it states that no later write of this build states again, is `unscoped` until `backfill-graph-store` runs again once every server runs this build (Backfilling the node and tuple store, below).

  - Any count of the five refuses the census, and the first rows and nodes of them are named on `census: project incomplete <kind> <id>: <class>` lines (`graphcensus.ProjectComplete`, the same read), each ending with its cure: `; run envoy-dispatch backfill-graph-store` for `missing`, `gone` and `unscoped`, which the backfill writes, but for a row naming a party the store refuses (one empty or holding white space), which no writer and no pass of the backfill writes a node for and whose line says no command cures it; for `orphaned`, `; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone`, since no backfill reads a node no row stands behind; and for `differs`, which a node in another project is at any state, that no command cures it: a node's project never moves, and a person must compare the row with its node.
    The refusal line names the same cures.
    An address past the store's bound is left out, as its writer leaves it out of the store.

It passes only when it checked more than zero rows of every kind it covers and found zero differences in both directions.
A total over the kinds is no such proof: two empty sides of one kind agree, so a kind that checked no row prints `census: store kind=<kind> checked no row` and the verdict refuses naming it.
A database the store does not exist in yet holds no kind to read: the census prints `census: store absent` and refuses, since it read nothing.

Two writes can state one fact twice by design and nothing reads wrong for it — a tuple at the `source_event` sentinel is outside both repeat keys, and the backfill writes every fact it cannot date from a row's own event at that sentinel — so the census counts nodes and projection rows, never tuples.

`envoy-dispatch census --store --sizing` adds the growth pass after that census, each line a driver can look for by its leading fields:
the write rate by kind over the last 28 days of `events`; the row count and total relation size of every table this branch's migrations touch; the tuples and nodes one write of each kind states, with how many such writes the window holds or, for a kind no table holds yet, is assumed to hold; the rows a day that puts in `graph_tuples` and in `graph_nodes`; the bytes a row each is measured at; and where each reaches in a year against `pgmigrate.CensusTableLimit`.
The kinds are a term for each kind R20 gives the five children of the parent change, each printed on a `census: sizing tuples-a-write ` line and a `census: sizing share ` line that names the child that moves it (`moved_by=`, one of the five names below), its writes inside the window and its share of the tuples a day.
Where a write states facts beyond its node, each such fact is a term of its own, counted over the writes that state it:

- `this-change`, this change itself: a comment's node and its three base attributes (visibility, state, and project or parties), and its `authored_by`, `anchored_to`, `owned_by` and aliases where its row names each; the node and three base attributes of an issue, an artifact, an ask and a message, and the `gone` state a document's removal states of its node (`artifact_removed`); a comment delivery's `delivered_to`; a block a version inserts afresh, restores, drops (its `gone` state) or moves to another parent (the old parent's retraction and the new one's assertion); a block reference's assertion and the retraction that may end it; and a person, a session, a role and a role's page, each counted over the ones the window records for the first time.

- `inbox-child`, the child that moves the inbox, the messages and the read state: a message's `authored_by` and `part_of`, and the tuples its target and its broadcast become; a reply's meaning tuple and its `part_of`; a comment's mentions; a person's part in a thread; the `delivered_to` of each write to every other participant of its thread and of an ask to the person it waits on, and the move of that person; the body blocks of a comment, a message and an ask, their links and their removal; a delivery attempt's node; and the message deliveries, read marks, clears, dismissals and snoozes.

- `blocks-child`, the child that moves issues, their documents, a block's text and rank, results and components: the text and rank values of each block whose text a version wrote; an issue's `child_of` and `needs`; an artifact's `part_of` its issue and a document version's node; a result's node with its values and tuples, its screenshots and its retraction; a component's node with its `part_of`, `depends_on` and `affects`; and a criterion's `authored_by`.

- `asks-child`, the child that moves decisions, readings, asks and their answers: an ask's `answer_state`, question, options, `authored_by`, `anchored_to` and `owned_by` that `ask.opened` states, and what its other `ask.*` events state, an edit, an answer, a resolution and a follower; a Keep; an ask block copy's `copied_from` (`ask_copy`), and an ask node's `invalid` reason and its retraction (`ask_invalid`, over `block.invalid`); and an agent's decision and its reading.

- `lenses-child`, the child that moves interactions, lenses, lens kinds, constraints and risks: an interaction and its frames, a lens and its finding blocks, a lens kind, a constraint and a risk.

Each term a table can count is read from tables that exist before this branch's first migration, so the growth pass runs on a database the store does not exist in yet, which is where R4 takes its readings; there the census prints `census: store absent` and passes on the growth pass alone, which refuses nothing.
No such table holds a block's parent, so the moved parents are counted by parsing each version the block index indexed in the window beside the one it indexed before, placing the blocks as `refs.PlaceBlocks` places them, and matching the two versions' blocks by their text, since a version's markdown names no paragraph's id; blocks of one document with equal text are matched in document order, so that term is exact except there, and its share line carries `versions_read=` and `versions_unreadable=`.
Each version is parsed against the block schema the store's type nodes declare, read in the census's own transaction, and against the schema this binary embeds only where the store holds no type node, so a type the store holds and the file lacks does not read as unreadable.
A kind production writes no row of before its child ships (a criterion, a decision, a reading, and every kind of `lenses-child`) has no history to read, so its term carries an assumed rate instead of reading zero, its `driver=` states that rate and the reason for it, and its share line ends `rate=assumed`.
A decision, a reading and a criterion are blocks of a document, whose node and placement the block terms count already, so each of those terms counts only the tuples it states beyond a block's.
It last prints the block-index reconciliation's backlog on two `census: sizing backlog ` lines, because a loop that falls behind fails nothing and nobody would otherwise see it:
`owed_documents=` is how many documents are owed a block index (`document_block_versions.version` null, or this build's mark `store_owed_at` set, by the backfill or by the block-index tick's marking of the documents the events after its build's cursor name, of a marking rule a build of this binary's rule lists, as the tick's own count reads it), and `oldest_owed_at=` is when the oldest of those debts was incurred, with `oldest_owed_age_seconds=` beside it and `against=` naming the time that age is measured to.
No column dates a null version, so a debt is dated by the write that owed it — the `created_at` of the latest markdown version the document holds, or the document's own `created_at` where it holds no version — and a document holding the backfill's mark is dated the same way, and the line says so under `dated_by=`.
The age is measured against the newest write the database recorded (the `created_at` of its highest `events` id) and not against `now()`, so two runs print one age; a database that recorded no event prints `none` and an age of zero.
The growth pass refuses nothing on size.
Once the store is backfilled `graph_tuples` stays past the limit, so a pass that refused on size would refuse every run;
the gate is the migration census's bounded-write rule instead, under which a pending migration writes rows of a table above the limit only as an insert of at most 1,000 literal rows or an update of at most 1,000 rows by their primary key (`pgmigrate.BoundedWriteRows`, "Pre-deploy census" above).
Beside each table at or above the limit now, and each store table that projection puts past the limit inside a year, the pass names that rule on a line of its own, with the table's verdict now (`absent` for a table the database does not hold) and its year's (`unprojected` for a table other than the two store tables):
`census: sizing bounded-writes table=graph_tuples now=inside year=past: a pending migration that writes rows of graph_tuples may write them only with bounded writes once it is above the limit (pgmigrate's census: an insert of at most 1,000 literal rows, or an update of at most 1,000 rows by their primary key)`.
So `--store --sizing` exits 1 only where the store census itself refuses and 2 where it could not make a read, and the pass's last line is always `census: sizing ok`.
A backlog refuses nothing either: how large a backlog is too large depends on the write rate the lines above it carry, and the driver that watches it decides.
Every figure comes from a count or from a timestamp the database already holds, so two runs over one unchanged database print the same output.
A store table holding fewer than ten thousand rows is too small to measure a bytes-a-row from, and the projection uses 783 bytes a row instead, measured when the store was built (1,050,010 tuples at a `pg_total_relation_size` of 822,673,408 bytes on PostgreSQL 18.6, table, seven indexes and TOAST);
the output says so on the line that uses it.
`--sizing` without `--store` is a usage error: it is that census's growth pass and not a census of its own.

### The type migrations of the block schema

`20261109051232` seeds the types, and each later change to a type is a migration of its own, which the store applies in this order:
Migration `20261113230000` is the first type change after `20261109051232` seeded the types: it adds `check`'s `ci_check` attribute node and moves every block type to version 4, the version `pmdoc/schema/blocks.json` declared at the time.
Migration `20261115130000` gives each type and attribute node the element versions of the manifest, `since` and `creatable_since`, which reach a store only as a migration.
Migration `20261123080000` adds `plan_task`'s `steps` attribute node and moves every block type to version 5, the version `pmdoc/schema/blocks.json` declared at the time.
It is the first type change written after the store's backfill (`backfill-graph-store`), which the releases from legion-envoy v34.11.0 on may have run over `graph_nodes` and `graph_tuples`, so it writes both tables by bounded writes alone (`boundedWrites`, Pre-deploy census, above): literal rows, and each block type's supertag node by its primary key, to the whole attributes the earlier type migrations left with the version moved (`TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema`).
Migration `20261125125701` adds `check`'s `subject` and `program` attribute nodes.
It sorts below `20261125125703_btree_gin` on purpose: a pending `create extension` takes the census's size exemptions from every later pending migration, and this migration needs them.
Each is read from version 6 and created from version 7.
It moves every block type to version 6, the version `pmdoc/schema/blocks.json` declared at the time.
Like `20261123080000`, it uses bounded writes alone.
Migration `20261127114415` adds `plan_task`'s `parent` attribute node, read from version 7 and created from version 8, and moves every block type to version 7 in the same shape.
It sorts above `20261125125703_btree_gin`, so it needs a store where `btree_gin` is applied already: its release follows the release that first holds `btree_gin`, as that migration's release note requires of every later migration, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes the census of each type migration with the migrations through `btree_gin` applied first.
Migration `20261128205540` adds `plan_task`'s `owner` attribute node, read from version 8 and created from version 9, and moves every block type to version 8.
It requires `btree_gin` to be applied first, as `20261127114415` does.
Migration `20261129030553` requires `20261128205540` to be applied first.
It adds `plan_task`'s `merges` attribute node, read from version 11 and created from version 12, and moves every block type to version 11.
This makes `owner` creatable without changing its node.
Migration `20261129151022` requires `20261129030553` to be applied first.
It also sorts above `20261129073743_pull_request_window_facts`, whose `create sequence` is off the census's keep-on list ([Pre-deploy census](#pre-deploy-census)) and takes the census's size exemptions from every later pending migration, so it needs a store where `20261129073743` is applied already: its release follows `legion-envoy-v35.69.0`, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes its census with the migrations through `20261129073743` applied first.
It makes `decision` and `reading` block types and adds their attribute nodes and `ask`'s `shaped`, each read from version 12 and created from version 13, marks `ask`'s `invalid` `markdown: false`, and moves every block type to version 12 in the same bounded shape.
The attribute nodes of `plan_task`'s `parent`, `owner` and `merges` stay as `20261127114415`, `20261128205540` and `20261129030553` wrote them, so this makes `merges` creatable without changing its node.
Migration `20261201075933` requires `20261129151022` to be applied first.
It adds the typed block `plan_role`, after `reading`, with its `type` and `model` attribute nodes, read from version 13 and created from version 14, and moves every block type from 12 to 13, writing on each type node the attributes `20261129151022` left on it but the version.
It moves `creatable_since` from 13 to 14 on `decision` and `reading` and on the attribute nodes of `decision`'s eight attributes and `ask`'s `shaped`, which `20261129151022` wrote, and leaves their `since` at 12, so a build at version 13 creates none of them: a raise of the version by a change that is not an element's writer sets that element's `creatable_since` to the new version plus one.
It also requires `20261129073743_pull_request_window_facts` to be applied first: that migration's `create sequence` takes the census's size exemptions from every later pending migration, as `btree_gin`'s `create extension` does, so its release, `legion-envoy-v35.69.0`, is applied before this one, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes this migration's census with the migrations through `20261129073743` applied first.
`TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema` runs it over a backfilled store of the release before (`releaseBeforePlanRole` in `supertag_nodes_test.go`), where it is the one pending type migration.

### The view over the store

Migration `20261109215947_graph_edges_tuples` re-states `graph_edges` with one arm over the current tuples and a `node_kind is null` test on each of the four arms whose relations the store now writes.
The new arm takes, for each `(from_kind, from_id, kind, to_kind, to_id)`, the newest tuple, which is an edge only while that newest one asserts, with `to_kind <> 'value'` so no attribute's value is an edge.
It renders a block's `in_document` as the `part_of` to its document the view has always answered, a block's `mentions` and its pointer kinds, and a comment's `anchored_to` and `owned_by`, the list `refs.TupleKinds` holds and the announcer writes into `server_build_announcements.tuple_kinds`;
the tuple's `at` is the row's `created_at` and its `legacy_source_seq` the row's `source_seq`.
No other kind the store writes is an edge of this view — `authored_by`, `delivered_to`, `held_by`, the alias tuples, `attribute_of`, and a session's or a page's `part_of` — and a `part_of` whose source is a block is left out too, since the view has no block-to-block row and a top-level block would otherwise be rendered twice.

Each row decides which arm answers it: each of the four old arms answers only the rows of its own table whose `node_kind` is null, and the tuple arm answers an edge of those kinds only while the projection row that names it carries its node — the `document_blocks` row of the block for `in_document`, the `block_refs` row of the pair for a pointer or a mention, and the `comments` row of the comment for `anchored_to` and `owned_by`.
One transaction writes both sides of a row — the writer that states a row's tuples names its node on the row — so the view answers each row exactly once, at every point of the backfill and not only at its end, and a row a previous release wrote during a roll, a row written after a rollback and a block past `refs.MaxBlockNodeBytes` each keep their answer from the old arm.
The join is what keeps a rollback whole, since a build of the previous release retracts nothing in the store: a row it deletes leaves its tuple standing and answers from neither arm, and a row it deletes and writes again with no node answers once, from its old arm.
The arm also answers no row for a node whose current `state` is `gone`, the test the backfill's pointer guard takes too, and a pointer a version dropped is retracted in the same statement that deletes its `block_refs` row.
`refs.BacklinkCounts` moves the same four arms the same way, each reading its own table for the rows that name no node and the tuples, through the same join, for the rest, so a count and the list behind it cannot disagree.
A pointer's allowed targets come from the attribute node once the store answers it (`block_pointer_targets`), read as `pmdoc/schemanodes.Read` installs the schema: through the current `attribute_of` tuple and from a live attribute node, so a change to an attribute's `targets` reaches every link of that attribute with no pass over documents nobody edits.
The reads of the `block_refs` rows themselves, a document's links out (`refs.Edges`) and `refs.BlockLinks`, make the same test of a row that names its node (`refs.blockRefListed`), so no reader lists a link another hides; a row that names no node keeps the `to_types` its index copied.
`TestGraphEdgesLosesEveryArmOverAMovedKind` reads the arm list back out of the catalogue and reads the whole view, the previous release's view over the same rows and each arm on its own before the backfill, after it, beside rows a previous release wrote and after a rollback that deletes and rewrites rows, with every backlink count and the store census beside them.


