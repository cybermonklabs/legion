# Optional servers for a target

`go_test`, `harness_test`, `deadline_test` (and so `with_tools_test`, which passes it on) and `bun_test` accept `services = ["postgres"]`, `["postgres_broker_template"]`, `["postgres_bun"]`, `["postgres_pg_stat"]`, `["seaweedfs"]`, `["nats"]`, `["nats_jetstream"]` or `["nats_jetstream_pool"]`, including combinations.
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
A Go target whose tests copy the broker's storetest template (`packages/envoy/internal/cipher/store/storetest`) names `postgres_broker_template` to find the template rather than build it: its server, `//bazel/postgres:server_broker_template`, starts on a copy of `//bazel/postgres:broker_template_cluster` (`postgres_server`'s `cluster`, which `bazel/postgres/pg_cluster_server.sh` starts), and gives the test `BROKER_TEST_DATABASE_URL` alone.
That cluster is a build step's (`postgres_cluster`, `bazel/postgres/cluster.bzl`): `bazel/postgres/pg_cluster.sh` starts `pg_server.sh`'s server on a new cluster, on a Unix socket alone, `packages/envoy/internal/cipher/store/storetest/prebuilt` builds the template there by `storetest.URL` in a plain build, and the script writes the server's command-line settings into the cluster's `postgresql.auto.conf`, so a server on a copy runs as `pg_server.sh`'s does.
The writer embeds the broker's migrations, so a change to them builds the cluster again.
The build action declares the server's and writer's runfiles and the pinned `@tar//:tar` with its runtime files; the service declares the cluster archive and the same tar to copy it.
In a race test binary the build compiles libpg_query's WebAssembly module under the race detector, about 10 s on two idle CPUs and over 20 s on two loaded ones, while each test that needs the template waits for it in a parallel slot.
A file a Bun target names in a `BUN_RUNNER_RUNFILE_ONLY_` variable, as `$(rlocationpath <label>)`, stays out of the runner's copy and is read through `TEST_SRCDIR`; `bun_test` writes `<name>_runfile_kinds`, each such file's kind as Bazel's `File.is_source` gives it, and `bazel/bun/runner.sh` refuses one that is a source file, which the copy would then hide.

The wrapper drops the target's `requires-network` and `local` and runs in the sandbox with `block-network`, so under linux-sandbox its tests reach only the servers it started, on a loopback of their own.
Two exceptions (`bazel/go/services.bzl`'s `service_test_tags`).
A Go owner tagged `requires-docker`, which names its `images`, runs with the `requires-network` that tag brings, in the runner's network namespace, where Docker answers and publishes its containers' ports, and stays cacheable, as every requires-docker test (`daemon_nats_grant_servers_test`: its grant rows start nats-server containers and open databases on its own Postgres); a `harness_test` or `bun_test` owner takes no images.
An owner tagged `no-sandbox` keeps it and stays external, cacheable or not.
It is for a test whose servers are its own while it still builds or runs host programs from the checkout; once its checkout reads are declared inputs, the test drops `no-sandbox` and runs in the sandbox.
`.bazelrc` disables network access by default for sandboxed build and test actions; an action that reads a job's server or another network input needs `requires-network`.
This requires a sandbox implementation that isolates the network, such as CI's linux-sandbox; processwrapper-sandbox does not enforce it.
Under gVisor, such as a build-cluster pod, a linux-sandbox action that gets a network namespace of its own fails (`"ioctl": Inappropriate ioctl for device`): gVisor refuses the loopback ioctl that namespace needs.
`.bazelrc` gives every action without `requires-network` such a namespace, so there add `build --sandbox_default_allow_network` to `~/.bazelrc`, which Bazel reads after the workspace's `.bazelrc`.
An action tagged `block-network` still gets the namespace with that line, so run those targets on a host whose kernel gives linux-sandbox its namespaces.
Every CI job that builds or tests runs its sandboxed actions under linux-sandbox, a container job's included, and refuses to run without it: `setup-bazel` adds the option lines of `.github/actions/setup-bazel/sandbox.bazelrc` to `~/.bazelrc` once it has a user namespace (`.github/ci-notes/ci-caches.md#the-sandbox`).
`--config=ci` pins no sandbox, so it runs on machines without that CI sandbox configuration.
On Linux with unprivileged user namespaces, run both canaries with `bazel --bazelrc=.github/actions/setup-bazel/sandbox.bazelrc test --config=ci //tools/testservices/sandboxcanary:all`.
One canary asks for a separate network namespace; the other checks that the default gives it one.
Both also check that the runner's sockets are unreachable.
CI adds its sandbox policy digest to the test environment, and both canaries declare `.bazelrc` because it sets the default network policy.
A sandboxed service owner carries `block-network`, or `requires-network` where it is `requires-docker`, and reuses results like any other test unless its target is tagged `external`, `local`, or `requires-network` without `requires-docker`: a sandbox exit keeps it `external`, which `cacheable` lifts only for `local`.
Outside the `requires-docker` exception, targets using `no-sandbox`, `requires-network` or `local` are also external by default.
`scripts/convert-uncached-tests.py` converts such tests a category at a time, from a census of what each one reached with the network blocked and no job server's URL set: a Go test that reached only the job's Postgres names `services = ["postgres"]`, and a test that reached nothing loses its sandbox exits.
Its report names each call it converts, pins or refuses, and why.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 16 and PgBouncer archives.
The PostgreSQL 18 service starts with pinned `en_US.utf8` and `C.utf8` locale data, lists only those locales when it initializes its catalog, and uses the pinned UTC timezone.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.
The daemon's `internal/ompsessions` takes its owned servers from its runfiles alone: `LEGION_TEST_POSTGRES16`, `LEGION_TEST_POSTGRES18` and `LEGION_TEST_PGBOUNCER` are the runfiles paths of `//bazel/postgres:bin_postgres16`, `:bin_postgres` and `:bin_pgbouncer`, with `:postgres16`, `:postgres` and `:pgbouncer` in `data`.
Its tests start PostgreSQL 16.16, PostgreSQL 18.7 and PgBouncer 1.25.2 as child processes, each on a unix socket in a directory of the test's own, so `ompsessions_test` and `ompsessions_left_settings_test` run in the sandbox and are cached; without those variables the tests fail under Bazel or `GITHUB_ACTIONS=true`, and skip elsewhere.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either opt-in, `tests3` keeps its container route.
