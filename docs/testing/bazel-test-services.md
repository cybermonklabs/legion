# Optional servers for a target

`go_test`, `harness_test`, `deadline_test` (and so `with_tools_test`, which passes it on) and `bun_test` accept `services = ["postgres"]`, `["postgres_bun"]`, `["postgres_pg_stat"]`, `["seaweedfs"]`, `["nats"]`, `["nats_jetstream"]` or `["nats_jetstream_pool"]`, including combinations.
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
Bun 1.4.4's SQL client refuses a SCRAM verifier of fewer than 4,096 iterations, and the postgres service's server stores one; a Bun target names `postgres_bun` instead (`//bazel/postgres:server_bun`, the same server with its verifier at 4,096 iterations, and the same three variables), and `bun_test` refuses `postgres` and `postgres_pg_stat`.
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

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 16 and PgBouncer archives.
The PostgreSQL 18 service starts with pinned `en_US.utf8` and `C.utf8` locale data, lists only those locales when it initializes its catalog, and uses the pinned UTC timezone.
`postgres_dispatch` supplies a prepared `storetest.Open` template to the Dispatch tests that select it.
Other callers, such as `api_access_cases_test`, select plain `postgres` and build the template on that server.
The Dispatch event-store proof clones the prepared PostgreSQL database and still checks the ClickHouse migrations that remain when it starts.
The `PostgresSnapshot` action builds the template from the embedded migrations and the test's PostgreSQL distribution, then archives the stopped cluster.
It builds on the Bazel host and records GNU libc and PostgreSQL's libc collation version as inputs, so hosts with matching inputs can share the cached archive.
Tests that restore an archive also run on the Bazel host, so PostgreSQL uses the collation runtime that prepared the template.
Each target that selects the snapshot unpacks it into its own writable directory.
Dispatch checks the template fingerprint before running tests, even with lazy template setup, and refuses an absent or stale template instead of migrating a replacement.
The Dispatch autovacuum and `pg_stat_statements` variants use the same archive with their own startup settings.
Tests of an empty cluster and native Go runs do not require the archive; a test that clones `template1` still gets an empty database.
`daemon_test` and `sandbox_postgres_test` select `postgres_daemon`; the other sandbox shards start no PostgreSQL server.
On the first request for a template or clone, the daemon fixture checks the restored database's fingerprint against its embedded migrations and claim-index definitions.
It refuses a missing or stale template without migrating it.
The owner loads the SQL catalog before cloning and closes the template to connections; a borrower checks the closed template and loads the catalog from its clone.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.
The daemon's `internal/ompsessions` takes its owned servers from its runfiles alone: `LEGION_TEST_POSTGRES16`, `LEGION_TEST_POSTGRES18` and `LEGION_TEST_PGBOUNCER` are the runfiles paths of `//bazel/postgres:bin_postgres16`, `:bin_postgres` and `:bin_pgbouncer`, with `:postgres16`, `:postgres` and `:pgbouncer` in `data`.
Its tests start PostgreSQL 16.16, PostgreSQL 18.7 and PgBouncer 1.25.2 as child processes, each on a unix socket in a directory of the test's own, so `ompsessions_test` and `ompsessions_left_settings_test` run in the sandbox and are cached; without those variables the tests fail under Bazel or `GITHUB_ACTIONS=true`, and skip elsewhere.

The timeline history part (`telemetry_containers_8_test`) puts its own ClickHouse data in a private directory in `/dev/shm` when that memory filesystem has at least 256 MiB free and the launcher can write there.
On other hosts it logs why it uses the test's disk directory instead.
Both routes use the same replicated fixture and table settings; other ClickHouse parts keep their existing storage.
The health check follows the test directory's restore marker to the memory-backed data directory.
An earlier marker cannot authorize a new restore; after falling back to disk, the launcher removes the old memory-backed marker link.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either, `tests3.Start` starts no container: it fails the test, naming `bazel test` of its target.

The migrated ClickHouse services in `//bazel/clickhouse` use a cached native backup of `events` and a startup file with its role definitions, grants and migration records.
The `state_before_*` targets apply only the migrations older than their cutoff, and `state_ci_wait_volume` also loads the historical CI rows before taking the backup.
`clickhouse_migrated` uses `//bazel/clickhouse:state_migrated`, and `clickhouse_before_starting_state` uses its cutoff fixture.
Both set `TELEMETRY_CLICKHOUSE_STATE` so the first `telemetrytest.Start` keeps the restored store and `Migrate` skips migrations already applied.
A later `Start` in the same binary, for example under `-test.count`, clears the store.
The `clickhouse` service starts empty and each test applies its migrations.
After migrating and before taking the backup, the fixture builder disables `fsync_after_insert` and `fsync_part_directory` on the test store's MergeTree tables so test inserts do not wait for other writes on a shared disk.
Production migrations keep the syncs that make acknowledged rows survive a crash.
`state_github_use_volume` keeps the GitHub history and its comparison clock in `events`, so restoring the database restores the clock with the rows it describes.
The seeded “future” report is later than that fixed comparison instant but all seeded clock dates precede the build's UTC day.
The seeded write times come from their fixed read times.
On Linux the fixture builder reserves its TCP ports until it exits, using the shared non-listening reservation.
It keeps four endpoint ports and one interserver port for each of migration, restore and restart.
ClickHouse can bind beside the reservations; an unrelated listener cannot take a port by binding normally or requesting port zero.
Test services still receive their ports from the test runner.
These outputs do not contain a server's data directory, stored password hashes or Keeper log.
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
