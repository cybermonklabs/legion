# Optional servers for a target

`go_test`, `harness_test` and `deadline_test` (and so `with_tools_test`, which passes it on) accept `services = ["postgres"]`, `["postgres17"]`, `["postgres_bun"]`, `["postgres_large"]`, `["postgres_dispatch"]`, `["postgres_dispatch_large"]`, `["seaweedfs"]`, `["moto"]`, `["nats"]`, `["nats_jetstream"]` or `["nats_jetstream_pool"]`, including combinations.
`bun_test` uses the same wrapper.
`bazel/go/services.bzl` maps each name to its server and the environment variables its tests read.
The macros wrap an opted-in target in a `rules_itest` `service_test`.
They wait for its health checks before the test starts and stop its servers when the target ends.

For a Go target, the service wrapper runs `<name>_run`, which runs the Go test `<name>_inner`; both inner targets are manual, and the Go test also carries `ci-inner`.
A deadline makes the public target a timed wrapper around `<name>_service`, bounding service startup, the test and cleanup.
Tools and checks compose with services; `services` defaults to empty.
A `go_test_part` inherits its base's services unless it selects its own.
A `go_test_part` with `shared = True` runs its base's inner Go test, compiled and linked once, under a deadline wrapper of its own, and takes `tools`, `images` and `check` as other parts do.
`bazel/tools/with-tools.sh` puts declared tools first on `PATH` and loads images before the binary runs; for a part with services, `<name>_run` does this after the services start.
With a check, `bazel/go/wrapper.sh` runs the binary and then the check over its log.
That deadline is the part's own, else its base's: a shared part of a base whose wrapper has no deadline names one, and `shared_deadline_refusal` in `bazel/go/defs.bzl` gives the refusal.
For a Bun target, the service wrapper runs `<name>_inner`, the manual sh_test of `bazel/bun/runner.sh` (of `bazel/tools/with-tools.sh` around it when the target names tools); the wrapper carries the runner's args and env, as a `harness_test`'s does, and both are built by `bazel/sh/defs.bzl`'s `service_runner_test`.
`bun_test` also takes `tools` (`bazel/tools/defs.bzl`): `with_tools_test` runs the runner under `bazel/tools/with-tools.sh`, so the declared tools are first on `PATH` and in their variables before the runner copies anything.
PostgreSQL services require SCRAM password authentication over TCP and use PostgreSQL's supported password-hashing defaults.
A file a Bun target names in a `BUN_RUNNER_RUNFILE_ONLY_` variable, as `$(rlocationpath <label>)`, stays out of the runner's copy and is read through `TEST_SRCDIR`; `bun_test` writes `<name>_runfile_kinds`, each such file's kind as Bazel's `File.is_source` gives it, and `bazel/bun/runner.sh` refuses one that is a source file, which the copy would then hide.

The wrapper drops the target's `requires-network` and `local` and runs in the sandbox with `block-network`, so under linux-sandbox its tests reach only the servers it started, on a loopback of their own.
Two exceptions (`bazel/go/services.bzl`'s `service_test_tags`).
A Go owner tagged `requires-docker`, which names its `images`, runs with the `requires-network` that tag brings, in the runner's network namespace, where Docker answers and the test reaches its containers' servers, on the runner's network or at their addresses on Docker's networks, and stays cacheable, as every requires-docker test; a `harness_test` or `bun_test` owner takes no images.
An owner tagged `no-sandbox` keeps it and stays external, cacheable or not.
It is for a test whose servers are its own while it still builds or runs host programs from the checkout; once its checkout reads are declared inputs, the test drops `no-sandbox` and runs in the sandbox.
`.bazelrc` disables network access by default for sandboxed build and test actions; an action that reads a job's server or another network input needs `requires-network`.
This requires a sandbox implementation that isolates the network, such as CI's linux-sandbox; processwrapper-sandbox does not enforce it.
Under gVisor, such as a build-cluster pod, a linux-sandbox action that gets a network namespace of its own fails (`"ioctl": Inappropriate ioctl for device`): gVisor refuses the loopback ioctl that namespace needs.
`.bazelrc` gives every action without `requires-network` such a namespace, so there add `build --sandbox_default_allow_network` to `~/.bazelrc`, which Bazel reads after the workspace's `.bazelrc`.
An action tagged `block-network` still gets the namespace with that line, so run those targets on a host whose kernel gives linux-sandbox its namespaces.
On GitHub Actions, `setup-bazel` configures Linux's namespace-isolating sandbox.
Both `bazel build` and `bazel test` use the runner's disk under Bazel's output base for their sandboxes.
This lets a cold `bazel test` unpack the Go modules and the Bun install together without filling a shared memory filesystem.
The sandbox's `TEST_TMPDIR` and private `/tmp` remain on a different filesystem from `/dev/shm`, so tests can exercise cross-filesystem operations.
`--config=ci` pins no sandbox, so it runs on machines without that CI sandbox configuration.
On Linux with unprivileged user namespaces, generate the Bazel options with `sandbox-rc.sh` and give them to Bazel, rather than reading `sandbox.bazelrc` directly: the mount of the committed `/etc/hosts` file exists only in the generated output, and its bytes go into the test cache key.

```sh
sandbox_rc=$(mktemp)
bash .github/actions/setup-bazel/sandbox-rc.sh > "$sandbox_rc" &&
  bazel --bazelrc="$sandbox_rc" test --config=ci //tools/testservices/sandboxcanary:all
```

One canary asks for a separate network namespace; the other checks that the default gives it one.
Both also check that the runner's sockets are unreachable.
The committed hosts file names no runner, so the options also give each sandboxed action the hostname `localhost`, which that file maps to loopback addresses, and both canaries check that the hostname is mapped so.
Without that name, a lookup of the runner's hostname goes to a nameserver that no action in a network namespace of its own reaches, and the musl resolver of Bazel's Alpine git waits out a 5-second timeout each time git, with no identity configured, looks the hostname up for a default identity, as it does to write a reflog entry.
CI adds its sandbox policy digest to the test environment, and both canaries declare `.bazelrc` because it sets the default network policy.
A sandboxed service owner carries `block-network`, or `requires-network` where it is `requires-docker`, and reuses results like any other test unless its target is tagged `external`, `local`, or `requires-network` without `requires-docker`: a sandbox exit keeps it `external`, which `cacheable` lifts only for `local`.
Outside the `requires-docker` exception, targets using `no-sandbox`, `requires-network` or `local` are also external by default.
`scripts/convert-uncached-tests.py` converts such tests a category at a time, from a census of what each one reached with the network blocked and no job server's URL set: a Go test that reached only the job's Postgres names `services = ["postgres"]`, and a test that reached nothing loses its sandbox exits.
Its report names each call it converts, pins or refuses, and why.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 17, PostgreSQL 16 and PgBouncer archives.
`postgres17` (`//bazel/postgres:server17`) is the nearest stand-in for Aurora PostgreSQL 17: PostgreSQL 17 with pgvector and without `pg_textsearch`.
Its `DISPATCH_TEST_DATABASE_URL` names a login that is no superuser and reads no superuser-only setting, so a target on it tests Dispatch's search without BM25 (`store_builtin_ranker_test`, and `builtin_ranker_test` in `internal/dispatch/api/tests/search`).
The database owner can create trusted extensions, including the `btree_gin` that Dispatch's migrations create.
The PostgreSQL 18 service starts with pinned `en_US.utf8` and `C.utf8` locale data, lists only those locales when it initializes its catalog, and uses the pinned UTC timezone.
`postgres_dispatch` (`//bazel/postgres:server_dispatch`) is the PostgreSQL 18 service with `storetest`'s Open template already in it, so a test that names it replays no migration.
`postgres_dispatch_large` is the same service with a larger reservation in `/dev/shm`, for a small test whose databases and write-ahead log pass 512 MiB together.
`postgres_large` (`//bazel/postgres:server_large`) has the same template and reserves more memory for a small test.
A test that needs an empty server, another template or a superuser's settings of its own names plain `postgres`.
The `PostgresSnapshot` action (`//bazel/postgres:dispatch_snapshot`) makes the template once from the embedded migrations and the pinned server, and archives the stopped cluster; each service unpacks its own writable copy.
The GNU libc version of the machine that runs Bazel is an input of the action, because PostgreSQL compares collations with it: machines of one version share the archive.
With remote execution, the workers build and restore the archive, and the image in their platform's properties is the key (`bazel/remote/README.md`).
`postgres_dispatch_client` uses the same template and pins the snapshot action to the Bazel client so a test with `requires-docker` restores it on a machine with the same GNU libc version.
The archive records the version it was made with, and a server on a machine of another version refuses it and names both; `pg_server_other_libc_test` checks that.
`storetest` checks the template's name and full digest before the first test and refuses an absent or stale one; it never migrates a replacement.
`postgres_speed_corpus` (`//bazel/postgres:server_speed_corpus`) is that service with the API tests' speed corpora also written: its action (`//bazel/postgres:speed_corpus_snapshot`) runs `buildspeedcorpus`, which makes Open's template and then each corpus `speedcorpus.Snapshots` names, at the newest migration's time.
Its env sets `DISPATCH_TEST_BAZEL_FILLED=1`, and `storetest.OpenFilled` of a `Filled` whose `Snapshot` is set then clones the archived corpus, which it checks by name (`dispatch_snapshot_` and a digest of the corpus's key and Open's digest), instead of writing it.
A test of that corpus that runs on any other service writes the corpus as before.
The action's key holds the migrations, the corpus's code and PostgreSQL, so an edit of a test file uses the cached archive, and an edit of `speedcorpus` builds it again.
With `check = True`, as this action sets, the action then checks its own archive (`pg_snapshot_check.sh`): it restores the archive on a server as the service does, builds the corpora again on a second server as `pg_snapshot.sh` built them (its settings, with no autovacuum, and its fixed clock), and fails unless `buildspeedcorpus compare` finds the two the same, in each table's rows, each relation's pages, tuples and all-visible pages, and the planner's column and extended statistics.
ANALYZE reads a random sample of a table with more rows than 300 times its statistics target, so for such a table the compare checks only that each statistic exists, and the archive's bytes differ between two builds.

The archive's bytes depend only on its inputs, so test results are shared between machines that each built it; `dispatch_snapshot_bytes_test` builds it again and compares, against another machine's build where the archive came from Bazel's cache.
The action's server runs with `fixed_clock.c` preloaded: its clock stands at the newest migration's time, and `initdb` gets a fixed process id and fixed random bytes, from which PostgreSQL makes the system identifier, the login nonce and the password's salt.
Every copy therefore has the same system identifier and the same password verifier, which is fine only for a test's own server on loopback.
No test's server has the library; `dispatch_server_clock_test` checks that.
A row that a migration wrote with `now()` carries the newest migration's time in a copy, not the test's: a test that needs a fresh row writes it.
A migration that stores random values, such as those of `gen_random_uuid()`, gives each build other bytes, so `dispatch_snapshot_bytes_test` fails on it.
When you change the action, also compare the SHA-256 of two builds with no cache on two machines: where nothing was cached, that test compares two builds of one machine.

A PostgreSQL service of a test with `size = "small"` keeps its data and log in a private directory under `/dev/shm` when there is room for its reservation: 512 MiB, 1,024 MiB for `postgres_dispatch_large`, or 2,048 MiB for `postgres_large`.
A service can also set `medium_shm_mib` to use `/dev/shm` for tests with `size = "medium"` when there is room for that reservation.
`postgres_dispatch` reserves 2,048 MiB for a medium test.
On a remote worker each test has a `/dev/shm` of its own of 1 GiB, so a service that reserves more keeps its files on the disk there.
So the cases of `cut_copies_answers_test` and `cut_copies_reads_test` are in two targets, and each runs one case at a time: two at once can fill more than 1 GiB.
That directory is `/dev/shm/legion-test-servers-<uid>/<MiB>.<random>`: a server of any kind that keeps its files there names what it reserves, and a new one leaves the running ones what they reserved and have yet to write.
The service keeps its files in the test's directory when `/dev/shm` cannot fit its reservation, when the test has no reservation for its size, or when `TEST_TMPDIR` is already in memory.
The launcher stops a service in `/dev/shm` if its files exceed twice its reservation, which fails its test.
Until then it takes room that others reserved, so a test of any service there can fail with "No space left on device" beside such a service.
The first line of `postgres-<port>.log` in the test's undeclared outputs says which place the service took and why, and the next service to start on the machine removes what a killed one left in `/dev/shm`.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.
The daemon's `internal/ompsessions` takes its owned servers from its runfiles alone: `LEGION_TEST_POSTGRES16`, `LEGION_TEST_POSTGRES18` and `LEGION_TEST_PGBOUNCER` are the runfiles paths of `//bazel/postgres:bin_postgres16`, `:bin_postgres` and `:bin_pgbouncer`, with `:postgres16`, `:postgres` and `:pgbouncer` in `data`.
Its tests start PostgreSQL 16.16, PostgreSQL 18.7 and PgBouncer 1.25.2 as child processes, each on a unix socket in a directory of the test's own, so `ompsessions_test` and `ompsessions_left_settings_test` run in the sandbox and are cached; without those variables the tests fail under Bazel or `GITHUB_ACTIONS=true`, and skip elsewhere.

A ClickHouse service that restores a state keeps its server's files in a private directory in `/dev/shm`, because on a busy disk the restore waits for each of its many small writes.
`clickhouse_ci_wait_volume` and `clickhouse_github_use_volume` stay on the disk: each serves one target, whose time limit leaves room for a slow restore, and theirs are the largest prepared stores.
`bazel/clickhouse/BUILD.bazel` gives each of the others the room, in MiB, that its server may fill.
A server gets its room where the free space of `/dev/shm` still holds it after every test server that runs there has filled its own.
The servers that run there share the directory `/dev/shm/legion-test-servers-<uid>`: each has a folder `<MiB>.<random>` in it, and the launcher of that server holds a lock on it.
The launchers count and take room under the lock of the directory, so of two that start together only one can take the last of it.
Without room, the launcher logs why in one line and uses the test's disk directory, where only the settings that turn syncs off protect the test from a busy disk.
A container has 64 MiB of `/dev/shm` by default, room for one or two such servers and for none of `clickhouse_volume_timeline` or `clickhouse_volume_timeline_held`; give a remote run of many of these targets more, for example `--shm 8Gi` with `$LEGION_REMOTE_TEST`.
Where `TEST_TMPDIR` is in memory already, as on GitHub Actions, the files stay there.
Both routes use the same replicated fixture and table settings.
The single-server services set Keeper's `max_log_file_size` to 0, because Keeper otherwise reserves 100 MiB of empty space for its log, more than the 64 MiB of `/dev/shm` that a container has by default.
Put a test on such a service only where its server's directory stays under the room: past it, a small `/dev/shm` can run full.
A statement that finds no space there fails with exception 243 (`NOT_ENOUGH_SPACE`) or 75 (`No space left on device`), and so does its test.
The room also has to hold what the test's largest insert reserves: before ClickHouse writes a block, it reserves free space in the store's filesystem for the block at its uncompressed size, and then about as much again for a projection that holds all the inserted columns.
Where less is free, it refuses the insert (`Cannot reserve ..., not enough space`), however little the files would take.
`clickhouse_volume_timeline` and `clickhouse_volume_timeline_held` have the largest room, 512 MiB; the first also serves the two tests that fill `events.github_deliveries` with one insert: with its projection that insert reserves up to 398 MiB, and the files of those tests take about 25 MiB.
Where less than 4 MiB of `/dev/shm` is free at a server's end, the launcher's line in the test's log says so, with what that server used of its room.
These files are memory, so the target's `resources:memory` tag has to cover the room beside the server's own limit.
The health check follows the test directory's restore marker to the memory-backed data directory.
An earlier marker cannot authorize a new restore; after falling back to disk, the launcher removes the old memory-backed marker link.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either, `tests3.Start` starts no container: it fails the test, naming `bazel test` of its target.

SeaweedFS test stores leave volume preallocation off: reserving each collection's whole logical volume size would consume blocks before the test writes data and, on tmpfs, consume memory.
`-volume.max=0` derives the volume count from available space; without preallocation, SeaweedFS also subtracts the unused capacity of existing writable volumes.
The logical volume-size limit therefore still affects admission even when allocated blocks are small.
Despite its `MB` suffix, `-master.volumeSizeLimitMB=128` means `128 * 1,048,576` bytes (128 MiB).
That gives headroom above `files.MaxObjectSize` (25 MiB) while keeping enough volume slots on small memory filesystems.
A second `Put` of the same bytes, as `TestS3AgainstAnS3CompatibleServer` makes, finds the stored object with a `HEAD` request and stores no second object.
Keep `one-collection.sh`'s checks before and after writes so a limit that makes a write grow a volume fails the test.
The checks catch that growth and a collection outside the expected ones; they do not catch every growth the master starts on its own.

The `moto` service starts moto's server on loopback and gives the test its URL in `AGENT_SECRETS_MOTO_URL`.
It runs the server from `//bazel/moto:runtime`: the `@moto_runtime` repository unpacks a pinned CPython and the pinned wheels of moto with flask and flask-cors into one tree, and one build action compiles its bytecode, so the test reads no package index and no host Python.
The pins are for x86_64 Linux only, so a target that names the service carries the `x86_64` tag.
No bot raises them: the author of a change that needs a newer moto or CPython raises the constants at the top of `bazel/moto/lock.py` and runs `python3 bazel/moto/lock.py` from the repository root, with `uv` on `PATH`, which writes `bazel/moto/moto.MODULE.bazel` again.

The migrated ClickHouse services in `//bazel/clickhouse` use a cached native backup of `events` and a startup file with its role definitions, grants and migration records.
They restore nothing else outside `events`, so a check of what a migration makes there, such as a settings profile, always finds none.
`state_change_base` holds the migrations whose versions the change's base has (`@envoy_migrations_base`), or all but the two newest where the change adds none or the run names no base.
Its build fails where the base holds no schema file at all, as after a move of the directory.
The `state_before_*` targets apply only the migrations older than their cutoff, and `state_ci_wait_volume` also loads the historical CI rows before taking the backup.
`clickhouse_claims`, `clickhouse_migrated`, `clickhouse_migrated_held`, `clickhouse_volume_migrated`, `clickhouse_volume_timeline` and `clickhouse_volume_timeline_held` use `//bazel/clickhouse:state_migrated`.
`clickhouse_replicas_first_migrated` restores that state on the first of two replicas only, and its test joins the second one to the store.
`clickhouse_migrated_in_memory` uses `state_change_base`: despite its name, its store always lacks at least one migration.
`clickhouse_before_phase_session_end`, `clickhouse_before_public_views_events_quota`, `clickhouse_before_starting_state`, `clickhouse_before_unknown_intervals` and `clickhouse_volume_before_check_attempts` each use the cutoff fixture of their name.
The tests of the migration runner (`TestTheRunnerRecordsWhenItAppliedEachVersion`, `TestTheMigrationsApplyBeforeTheCIStreamExists`, `TestTwoRunnersApplyEachVersionOnceUnderTheKey` and `TestARunnerThatLostItsKeySendsNoFurtherStatement`) start from `clickhouse_before_public_views_events_quota`, one test to a target, and apply the migrations that its store lacks, the two newest when it was set.
Each new migration adds its own time to theirs: when they apply more than about five, move their cutoff forward, and leave at least two to apply, so that the two runners race over more than one version and the runner that loses its key after its first version leaves at least one to the other.
`clickhouse_claims` caps the server at 3.2 GiB of memory, the services with `volume` in their name at 1.6 GiB, and the others at 819 MiB.
Each service that restores a state sets `TELEMETRY_CLICKHOUSE_STATE` so the first `telemetrytest.Start` keeps the restored store and `Migrate` skips migrations already applied.
A later `Start` in the same binary, for example under `-test.count` or in a second top-level test, clears the store, and the test applies the migrations that it needs again, unless it sets `KeepSchema`, or its service also names the state in `TELEMETRY_CLICKHOUSE_BACKUP_RUNFILE` (with the state in the service's `data`).
Then a later `Start` on one server clears the store and restores the same backup and startup file (`telemetrytest.RestoreStore`), so each test of the target starts from the store the first one got.
`clickhouse_migrated_held`, `clickhouse_volume_timeline` and `clickhouse_volume_timeline_held` use this path.
A later `Start` on two replicas always clears the store, and the test applies the migrations again.
The two tests of the later migrations fail at a later `Start` instead, because they need the prepared store: repeat them with `--runs_per_test`.
So a test saves that time where it is the first of its target to start the store, where the tests of the target share one store, or where its service names its backup.
Before the first restore, the launcher reads the ClickHouse executable in 16 parts at once.
On a busy disk, a server that reads the executable one page at a time for its integrity check can spend most of the test waiting for it.
After eight seconds, the timeout sends a stop signal to the shell that started the readers.
That shell kills its readers and waits for them to exit.
The timeout kills the whole group if the shell is still running one second later.
The server starts even if a reader fails or the launcher cannot write the warning.
The server still checks its executable, and the read and restore count against the test's time limit.
The `clickhouse` service starts empty and each test applies its migrations.
The two replicas of `clickhouse_replicas` start empty too; a later `Start` that sets `KeepSchema` keeps their schema only when an earlier test of the same binary reset both replicas and its first migration then applied as many migrations as `Options.Migrations` gives, each replica's ledger held exactly those versions, and each replica still held, after the migration, the mark written into a Memory table on it before the migration, which a replica that starts again does not hold, and `MigrateSchema` fails the test when one of those checks fails; a second such `Start`, or one after a store was reset or a replica stopped or killed, clears both replicas, and the test migrates them again.
The test of one migration applies the migrations up to that one and no later one, with `migrateThrough` in `telemetry/store_test.go`, so that its time does not grow with each new migration.
Four tests apply all of them on purpose.
`TestLegionReaderReadsNoCICopyOfAPrivateRepository` and `TestAResultStoredBeforeCheckAttemptsReachesNoPublicView` each ask what the newest public views show of a row stored earlier.
`TestAStoredRecoveredLaunchStartsAtItsPostUntilItsMarkAndRefresh` and `TestAStoredVisitAfterAPhaseVisitStartsInsideItUntilItsMarkAndRefresh` each ask what a whole upgrade leaves of the visits stored before it: no migration may change them.
`TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes` guards what those tests do not see: it takes a store with rows through the newest migrations, counts every table's rows before and after them, and reads the fields of what arrives after them.
`TestEachLaterMigrationRunsAgainOverWhatItMade` sends each of those files a second time, on a store without event rows.
Both start from `state_change_base`, so they apply what a running store has yet to apply, and their time grows with the migrations of one change, not with the schema.
`TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes` refreshes the timeline once before the migrations and, to save time, not after them.
In `ci` the base is `main`'s side of the tested merge, so an old branch adds none of `main`'s files, and in a merge group it is the `main` commit under the group, so the new files of the whole group run together.
Where the change adds none, the store lacks the base's two newest files, so that one pass of the runner applies several: the boot test of `cmd/dispatch` applies one.
A migration that merges with an older version than the newest stored one runs over stored rows too, after the newer ones, as a running store applies it.
After its merge a migration runs over stored rows once more, in the run of the push to `main`, whose base is the last `main` commit that passed; after that only while it is one of the two newest and the change adds none.
The test stores its rows at the base's schema, so a change's migration does not meet rows that an older release stored, for example from before a column existed.
An edit of an older file is neither tested over them nor sent a second time: a store that has recorded the version skips the file (`MigrateWith` in `telemetry/migrate.go`), so the edit reaches only a store that has yet to apply it.
Such a store can hold rows, as production does between the file's merge and its deploy, so write an edit of a file that is not deployed yet as a new migration if it changes what happens to rows.
The log of both tests names the files that the run applied.
A plain local run names no base, so it applies the two newest files; to test the files of a change alone there, stage the base as the header of `bazel/change_base.bzl` shows.
Leave `state_before_phase_session_end` cut before `20261227063300`: the two tests of the stored visits need the store just before that migration.
After migrating and before taking the backup, the fixture builder disables `fsync_after_insert` and `fsync_part_directory` on the test store's MergeTree tables so test inserts do not wait for other writes on a shared disk.
Production migrations enable both settings on most of the store's MergeTree tables so that acknowledged rows survive a crash.
Every ClickHouse service in `//bazel/clickhouse` runs with `fsync_metadata` off, because a restore writes a metadata file for each table and view, almost one at a time, and would wait for a busy disk at each of them.
A server on the disk that a test stops or kills loses none of these files, since the kernel already holds them; only a crash of the machine could lose one.
A server in `/dev/shm` starts in a new, empty directory each time and has none of its earlier files, so put no test that restarts its server on such a service.
The stop of a server counts in its test's time limit, and nothing reads a single server after its test has ended, so its stop is a kill.
A service that restores a state gets `SIGTERM`, on which `run-clickhouse.sh` kills the server and waits for it.
After a test, the runner under `bazel test` signals only the launcher; a kill of the launcher would leave an in-memory server's directory in `/dev/shm`, and the server itself to Bazel, which kills what a target leaves running.
When the target's own time limit ends the test, the runner kills the launcher, so there an in-memory server's directory does stay in `/dev/shm`.
The next such server to start removes it: the launcher and `run-clickhouse.sh` hold the folder's lock, and both have ended by then.
In the other single-server services the launcher becomes the server, so the runner kills it with `SIGKILL`.
The launcher turns ClickHouse's watchdog off, so that the process it kills is the server.
The two replicas get `SIGTERM` after a test; a test that stops or kills one of them names the signal itself.
The single-server services and the replicas' own Keeper set Keeper's `min_time_between_fsyncs_ms` to 0: at its default of 5, Keeper starts no flush sooner than 5 ms after the last one started, and creating a table or view makes several Keeper writes, one after the other.
Each write still waits for its own flush, which does not sync the disk, because both Keeper configurations turn `force_sync` off.
No ClickHouse service here merges `system.query_log`; `bazel/clickhouse/config.xml` says why.
`state_github_use_volume` keeps the GitHub history and its comparison clock in `events`, so restoring the database restores the clock with the rows it describes.
The seeded “future” report is later than that fixed comparison instant but all seeded clock dates precede the build's UTC day.
The seeded write times come from their fixed read times.
On Linux the fixture builder reserves its TCP ports until it exits, using the shared non-listening reservation.
It keeps four endpoint ports and one interserver port for each of migration, restore and restart.
ClickHouse can bind beside the reservations; an unrelated listener cannot take a port by binding normally or requesting port zero.
Test services still receive their ports from the test runner.
These outputs do not contain a server's data directory, stored password hashes or Keeper log.
On restart, the launcher replaces the private configuration files rather than writing into the old copies, which can inherit read-only modes from the declared inputs.
Each service restores its own replicated store and Keeper state before answering its health check.
It checks the restored rows and refreshes the snapshots that depend on the current time without rerunning the migrations or the volume fill.
The restorer pauses default-volume merges while it loads the fixture, checks the active-part row count and refreshes snapshots.
Merges can compact physical rows without losing logical data.
The restorer resumes merges before publishing readiness.
The restore uses ClickHouse's own refresh pause while loading tables and by default leaves the running service's startup pause off.
Tests that reset the database can then create enabled refresh views.
A successful `SYSTEM WAIT VIEW` does not show that a disabled view ran; the test helper checks that the view is enabled, and consumers check the resulting rows.
`clickhouse_migrated_held` and `clickhouse_volume_timeline_held` keep that startup pause on (`CLICKHOUSE_HOLD_VIEWS` in `bazel/clickhouse/BUILD.bazel`), so every refreshable view stays held from the server's start through each restore, and they give their tests `TELEMETRY_CLICKHOUSE_HOLDS_VIEWS`.
Their restorer (`storestate -restore -hold-views`, `telemetrytest.RestoreHeldFixture`) starts each snapshot view of the startup file for one refresh, holds it again, and fails unless every view is held at its end.
Each test names the views it refreshes (`needViews` in `telemetry/timeline_stored_test.go`), and its first refresh of a view starts that view.
The helper refuses requests to refresh views the test has left held.
A held view that has never run runs as it starts, whatever its schedule, so the start cannot come before that first refresh without one refresh more.
The startup file carries the seeded timeline changes without the build server's write times, so the restored server timestamps those rows itself.
After that extraction, the fixture builder rejects values at or after its start time in timestamp and date fields stored in active `events` parts from the MergeTree engine family.
It compares `DateTime` and `DateTime64` to the start second, and `Date` and `Date32` to that UTC day, including values in nullable fields, arrays and tuples.
For the GitHub aggregate states, the builder checks the winning timestamp in `last_report`.
It compares the stored `last_leaving` state with two states weighted at the fence, using distinct flags: a winning stored weight at or after the fence prevents at least one of those flags from winning.
Only `github_rate_stream_hours.first_previous_read_at` treats its exact `2105-12-31` representation of a missing previous read as non-time; the original nullable input is still scanned like any stored clock.
It refuses stored types with declared timestamp fields it cannot inspect.
It ignores views, aliases, and values synthesized for columns absent from a part.
It cannot detect timestamps stored as text, numbers, or dynamically typed values, or values older than the cutoff.
Before export, the builder checks the `events` database engine, UUID and Keeper path in the running server's system catalogues.
It also checks the table UUID prefix.
The database check does not certify which spellings the SQL rewriter recognizes or validate other Keeper state.
Compare the output tree's paths and file digests from independent cache-cold builds when you change how this fixture is made; a successful restore alone cannot detect bytes that vary across nodes.
