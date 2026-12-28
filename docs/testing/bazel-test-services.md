# Optional servers for a target

`go_test`, `harness_test` and `deadline_test` (and so `with_tools_test`, which passes it on) accept `services = ["postgres"]`, `["postgres17"]`, `["postgres_bun"]`, `["postgres_large"]`, `["postgres_pg_stat"]`, `["seaweedfs"]`, `["nats"]`, `["nats_jetstream"]` or `["nats_jetstream_pool"]`, including combinations.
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
That deadline is the part's own, else its base's: a shared part of a base whose wrapper has no deadline names one, and `shared_deadline_refusal` in `bazel/go/defs.bzl` gives the refusal, which `bazel/go/testdata/wrapped/contract.bzl` holds.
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
On GitHub Actions, `setup-bazel` configures Linux's namespace-isolating sandbox and mounts a dedicated tmpfs at `/mnt/legion-bazel-sandbox` for test sandboxes, including their `TEST_TMPDIR` and private `/tmp`.
The mount is outside `/dev/shm`, which Bazel makes writable in every action, and has a different filesystem device so tests can exercise real cross-filesystem operations.
Its `size=50%` is a ceiling, not reserved memory: both tmpfs mounts, the tests and Bazel share the runner's RAM.
`--config=ci` pins no sandbox, so it runs on machines without that CI sandbox configuration.
On Linux with unprivileged user namespaces, the manual canary command also requires that mount.
If `setup-bazel` has not mounted it, create it before running the canaries:

```sh
sudo mkdir -p /mnt/legion-bazel-sandbox
sudo mount -t tmpfs -o "size=50%,nosuid,nodev,mode=0700,uid=$(id -u),gid=$(id -g)" tmpfs /mnt/legion-bazel-sandbox
bazel --bazelrc=.github/actions/setup-bazel/sandbox.bazelrc test --config=ci //tools/testservices/sandboxcanary:all
```

Keep it mounted while Bazel is running; run `bazel shutdown` before `sudo umount /mnt/legion-bazel-sandbox`.
One canary asks for a separate network namespace; the other checks that the default gives it one.
Both also check that the runner's sockets are unreachable.
CI adds its sandbox policy digest to the test environment, and both canaries declare `.bazelrc` because it sets the default network policy.
A sandboxed service owner carries `block-network`, or `requires-network` where it is `requires-docker`, and reuses results like any other test unless its target is tagged `external`, `local`, or `requires-network` without `requires-docker`: a sandbox exit keeps it `external`, which `cacheable` lifts only for `local`.
Outside the `requires-docker` exception, targets using `no-sandbox`, `requires-network` or `local` are also external by default.
`scripts/convert-uncached-tests.py` converts such tests a category at a time, from a census of what each one reached with the network blocked and no job server's URL set: a Go test that reached only the job's Postgres names `services = ["postgres"]`, and a test that reached nothing loses its sandbox exits.
Its report names each call it converts, pins or refuses, and why.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 17, PostgreSQL 16 and PgBouncer archives.
`postgres17` (`//bazel/postgres:server17`) is the nearest stand-in for Aurora PostgreSQL 17: PostgreSQL 17 with pgvector and without `pg_textsearch`.
Its `DISPATCH_TEST_DATABASE_URL` names a login that is no superuser and reads no superuser-only setting, so a target on it tests Dispatch's search without BM25 (`store_builtin_ranker_test`, `api_builtin_ranker_test`).
The database owner can create trusted extensions, including the `btree_gin` that Dispatch's migrations create.
The PostgreSQL 18 service starts with pinned `en_US.utf8` and `C.utf8` locale data, lists only those locales when it initializes its catalog, and uses the pinned UTC timezone.
A PostgreSQL service of a test with `size = "small"` keeps its data directory and the log it writes in a private directory under `/dev/shm`, so that a busy disk does not delay it, where that memory filesystem has room for what the service reserves: 512 MiB, or 2,048 MiB for `postgres_large`.
That directory is `/dev/shm/legion-test-servers-<uid>/<MiB>.<random>`: a server of any kind that keeps its files there names what it reserves, and a new one leaves the running ones what they reserved and have yet to write.
A larger test's service stays in the test's own directories, and so does a small test's without that room or where `TEST_TMPDIR` is in memory already.
A PostgreSQL service in `/dev/shm` can take more than it reserves, and is stopped only when its files pass twice that, which fails its test: write less data in that test, or put it on `postgres_large`.
Until then it takes room that others reserved, so a test of any service there can fail with "No space left on device" beside such a service.
The first line of `postgres-<port>.log` in the test's undeclared outputs says which place the service took and why, and the next service to start on the machine removes what a killed one left in `/dev/shm`.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.
The daemon's `internal/ompsessions` takes its owned servers from its runfiles alone: `LEGION_TEST_POSTGRES16`, `LEGION_TEST_POSTGRES18` and `LEGION_TEST_PGBOUNCER` are the runfiles paths of `//bazel/postgres:bin_postgres16`, `:bin_postgres` and `:bin_pgbouncer`, with `:postgres16`, `:postgres` and `:pgbouncer` in `data`.
Its tests start PostgreSQL 16.16, PostgreSQL 18.7 and PgBouncer 1.25.2 as child processes, each on a unix socket in a directory of the test's own, so `ompsessions_test` and `ompsessions_left_settings_test` run in the sandbox and are cached; without those variables the tests fail under Bazel or `GITHUB_ACTIONS=true`, and skip elsewhere.

A ClickHouse service keeps its server's files in a private directory in `/dev/shm`, because on a busy disk a restore, and the migrations of an empty store, wait for each of their many small writes.
The two replicas and their Keeper share one such directory: the Keeper's launcher takes it, and removes it when the Keeper ends, after both replicas.
Each replica has a fixed folder in it, so a replica that a test stops or kills finds its files when it starts again; `StartServer` fails the test where it does not.
`clickhouse_ci_wait_volume` and `clickhouse_github_use_volume` stay on the disk: each serves one target, whose time limit leaves room for a slow restore, and theirs are the largest prepared stores.
`bazel/clickhouse/BUILD.bazel` gives each of the others the room, in MiB, that its server may fill.
A server gets its room where the free space of `/dev/shm` still holds it after every test server that runs there has filled its own.
The servers that run there share the directory `/dev/shm/legion-test-servers-<uid>`: each has a folder `<MiB>.<random>` in it, and the launcher of that server holds a lock on it.
The launchers count and take room under the lock of the directory, so of two that start together only one can take the last of it.
Without room, the launcher logs why in one line and uses the test's disk directory, where only the settings that turn syncs off protect the test from a busy disk.
A container has 64 MiB of `/dev/shm` by default, room for one or two such servers and for none of `clickhouse_volume_timeline`; give a remote run of many of these targets more, for example `--shm 8Gi` with `$LEGION_REMOTE_TEST`.
A remote run whose own `--sh` or `--script` command starts Bazel needs `--shm` as well: 1 GiB plus 512 MiB for each CPU, and at most 8 GiB.
Where `TEST_TMPDIR` is in memory already, as on GitHub Actions, the files stay there.
Both routes use the same replicated fixture and table settings.
Every service sets Keeper's `max_log_file_size` to 0, because Keeper otherwise reserves 100 MiB of empty space for its log, more than the 64 MiB of `/dev/shm` that a container has by default.
Put a test on such a service only where its server's directory stays under the room: past it, a small `/dev/shm` can run full.
A statement that finds no space there fails with exception 243 (`NOT_ENOUGH_SPACE`) or 75 (`No space left on device`), and so does its test.
The room also has to hold what the test's largest insert reserves: before ClickHouse writes a block, it reserves free space in the store's filesystem for the block at its uncompressed size, and then about as much again for a projection that holds all the inserted columns.
Where less is free, it refuses the insert (`Cannot reserve ..., not enough space`), however little the files would take.
`clickhouse_volume_timeline` has the largest room, 512 MiB, and also serves the two tests that fill `events.github_deliveries` with one insert: with its projection that insert reserves up to 398 MiB, and the files of those tests take about 25 MiB.
`clickhouse_claims_migrated` needs about 38 of its 48 MiB: its test's files take up to 20.5 MiB, and one insert reserves 17.16 MiB beside them, so 32 MiB refuse that insert.
Where less than 4 MiB of `/dev/shm` is free at a server's end, the launcher's line in the test's log says so, with what that server used of its room.
These files are memory, so the target's `resources:memory` tag has to cover the room beside the server's own limit.
The health check follows the test directory's restore marker to the memory-backed data directory.
An earlier marker cannot authorize a new restore; after falling back to disk, the launcher removes the old memory-backed marker link.

A ClickHouse server uses more than one processor at once, and on a crowded machine its reads run past the product's limit of 5 s.
So a target that starts one takes a `clickhouse_test`, a resource of the machine that runs Bazel: `clickhouse_test_tags` in `bazel/go/services.bzl` adds the tag from the target's `services`.
`.bazelrc` gives a machine half as many as it has processors, and `bazel/full-suite.sh` counts the processors of its container.
On a runner that `.github/actions/setup-bazel` sets up, the number is at least four.
`--local_test_jobs` turns this limit off, because Bazel then reads no `resources:` tag of a test.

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

The migrated ClickHouse services in `//bazel/clickhouse` use a cached native backup of `events` and a startup file with its role definitions, grants and migration records.
They restore nothing else outside `events`, so a check of what a migration makes there, such as a settings profile, always finds none.
`state_change_base` holds the migrations whose versions the change's base has (`@envoy_migrations_base`), or all but the newest where the change adds none or the run names no base.
Its build fails where the base holds no schema file at all, as after a move of the directory.
`old_rows` gives a state the rows that an old release stored: before the migration of the named version runs, the builder stores the file's rows, so that migration and every later one runs over them.
Where the state has a base, only the base's migrations run before the rows are stored, so a change's own older file runs over them too.
`state_change_base` holds the timelines of six issues and one CI job that way, stored before `20261224013000`.
`state_old_rows` holds a check's results, stored before `20261222150341`, and GitHub's deliveries of two repositories, stored before `20261222101353`.
The files in `telemetry/testdata/old-rows` hold what commit `05bd59927212` of 23 December 2026 publishes, or for the deliveries commit `acb602d40369` of 22 December; a change of today's messages leaves them as they are.
To add a file of old rows:

- Take a release that stored such rows before the migration, and let its own code print the messages, with `Publish.Messages` in `telemetrytest/cases.go` or the functions of `internal/contracts`.

- Write each message as a row of `events.bus`, and each project's visibility as a row of `events.project_visibility` with `is_snapshot` 1, as a boot of Dispatch stores it.

- Give the rows a project and a repository that no test uses, and fixed times: `written_at` in the row, and `issued_at` in a message that has the time of the printing.

- Name the file in `exports_files` of `telemetry/BUILD.bazel`, and with its version in the state's `old_rows`, where the builder refuses a second file for one version.

- Read the rows in a test, so that it fails when the file is empty.

The builder waits until no mutation is open, and fails after two minutes with the name of one that is; no view refreshes while it builds.
It refuses a backup with rows in a table that has a TTL, because a store from the cache can be older than the TTL.
The `state_before_*` targets apply only the migrations older than their cutoff, and `state_ci_wait_volume` also loads the historical CI rows before taking the backup.
`clickhouse_migrated`, `clickhouse_volume_migrated`, `clickhouse_volume_timeline` and `clickhouse_claims_migrated` use `//bazel/clickhouse:state_migrated`.
`clickhouse_change_base` uses `state_change_base`, so its store always lacks at least one migration.
`clickhouse_before_starting_state` and `clickhouse_before_unknown_intervals` each use the cutoff fixture of their name, and `clickhouse_volume_old_rows` uses `state_old_rows`, which holds every migration.
`clickhouse_claims_migrated` caps the server at 3.2 GiB of memory, the services with `volume` in their name at 1.6 GiB, and the others at 819 MiB.
Each service that restores a state sets `TELEMETRY_CLICKHOUSE_STATE` so the first `telemetrytest.Start` keeps the restored store and `Migrate` skips migrations already applied.
A later `Start` in the same binary, for example under `-test.count` or in a second top-level test, clears the store, and the test applies the migrations that it needs again, unless it sets `KeepSchema`.
The two tests of the later migrations and the two that read `state_old_rows` fail at a later `Start` instead, because they need the prepared store: repeat them with `--runs_per_test`.
So a test saves that time only where it is the first of its target to start the store, or where the tests of the target share one store.
A target of `CONTAINER_PARTS` in `packages/envoy/internal/dispatch/telemetry/BUILD.bazel` gets `clickhouse_migrated` unless its row in `_CLICKHOUSE_SERVICE` names another service.
The `clickhouse` and `clickhouse_volume` services start empty, and each test on them applies the migrations that it needs.
Name one of them only for a test of the migration run itself, of rows written before a migration where no prepared state ends before it, of what a migration makes outside `events`, or of a store with no schema.
The test of one migration applies the migrations up to that one and no later one, with `migrateThrough` in `telemetry/store_test.go`, so that its time does not grow with each new migration.
`TestLegionReaderReadsNoCICopyOfAPrivateRepository` and `TestAResultStoredBeforeCheckAttemptsReachesNoPublicView` ask what the newest public views show of a private row stored earlier.
They read `state_old_rows` and apply no migration, so their time does not grow.
A later migration that shows such a row fails them only in the views that they read: `github_deliveries_public`, and `dispatch_events_public`, `issue_check_results_public` and `issue_events_public`.
`TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes` guards what those tests do not see: it takes a store with rows through the newest migrations, waits for their mutations, and reads the fields of what arrives after them.
It counts every table's rows before and after them, and compares each row of the tables in its list `writtenOnce`, which no refresh fills again, such as `bus`, `issue_facts` and `project_visibility_ranked`.
`TestEachLaterMigrationRunsAgainOverWhatItMade` sends each of those files a second time, and reads no rows after it.
Both start from `state_change_base`, so they apply what a running store has yet to apply, and their time grows with the migrations of one change, not with the schema.
`TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes` refreshes the timeline once before the migrations and, to save time, not after them.
In `ci` the base is `main`'s side of the tested merge, so an old branch adds none of `main`'s files, and in a merge group it is the `main` commit under the group, so the new files of the whole group run together.
A migration that merges with an older version than the newest stored one runs over stored rows too, after the newer ones, as a running store applies it.
After its merge a migration runs over stored rows once more, in the run of the push to `main`, whose base is the last `main` commit that passed; after that only while it is the newest and no change adds one.
Two sets of rows meet the change's migrations: those that the test stores at the base's schema, and the old rows of `state_change_base`, from before some columns existed.
The test compares the rows of both sets and one issue's timeline of each, and reads the parsed columns of its own CI jobs and of the deliveries.
An edit of an older file runs over old rows only in the builder, where the version is not below the file's cutoff, and it is not sent a second time: a store that has recorded the version skips the file (`migrate` in `telemetry/migrate.go`), so the edit reaches only a store that has yet to apply it.
Such a store can hold rows, as production does between the file's merge and its deploy, so write an edit of a file that is not deployed yet as a new migration if it changes what happens to rows.
The log of both tests names the files that the run applied.
A plain local run names no base, so it applies the newest file alone; to test two new files there, stage the base as the header of `bazel/change_base.bzl` shows.
After migrating and before taking the backup, the fixture builder disables `fsync_after_insert` and `fsync_part_directory` on the test store's MergeTree tables so test inserts do not wait for other writes on a shared disk.
Production migrations enable both settings on most of the store's MergeTree tables so that acknowledged rows survive a crash.
Every ClickHouse service in `//bazel/clickhouse` runs with `fsync_metadata` off, because a restore writes a metadata file for each table and view, almost one at a time, and would wait for a busy disk at each of them.
A replica that a test stops or kills loses none of these files, since the kernel already holds them; only a crash of the machine could lose one.
A single server in `/dev/shm` starts in a new, empty directory each time and has none of its earlier files, so put a test that restarts its server on the replicas.
The stop of a server counts in its test's time limit, and nothing reads a server after its test has ended, so its stop is a kill.
A replica's launcher becomes the server, so the runner kills it with `SIGKILL`; every other launcher stays and gets `SIGTERM`, on which it kills the server, because a kill of the launcher would leave the server running and its directory in `/dev/shm`.
The builder of the prepared states runs `run-clickhouse.sh` with no room, so there too it becomes the server: the builder's `SIGTERM` has to shut the server down, not kill it.
When the target's own time limit ends the test, the runner kills the launcher too, so there the directory does stay in `/dev/shm`.
The next such server to start removes it: the launchers hold the folder's lock, and have ended by then.
The launcher turns ClickHouse's watchdog off, so that the process it kills is the server.
A test that stops or kills a replica names the signal itself.
On `SIGTERM` ClickHouse waits up to 30 s for open HTTP connections, idle ones too, so `StopServer` first closes those that the test's own clients left open.
After a failed restore the launcher kills the server too, so the last lines of the server's log, which it writes through a queue, can be missing there.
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
The restore uses ClickHouse's own refresh pause while loading tables and leaves the running service's startup pause off.
Tests that reset the database can then create enabled refresh views.
A successful `SYSTEM WAIT VIEW` does not show that a disabled view ran; the test helper checks that the view is enabled, and consumers check the resulting rows.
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
