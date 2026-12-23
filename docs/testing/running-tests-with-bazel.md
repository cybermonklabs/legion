# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # first bus shard, under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

For a pushed public commit, [run named Go tests on GitHub Actions](../../scripts/e2e/docs/github-hosted-runner.md#named-go-tests).
Use [the daemon Go build Job](../../scripts/e2e/docs/daemon-go-job.md) for private inputs, unpushed commits, or worker-image tests.

CI chooses its tests from the Bazel graph alone; no other list of targets exists.
The `targets` job of `.github/workflows/ci.yaml` runs `.github/scripts/ci-targets/targets.py`, which selects on a pull request the tests bazel-diff finds the change reaches (every test where the change edits a file a run of `ci.yaml` executes, an option line of `.bazelrc`, or the program every test runs under, below).
It selects every test on a merge group, the merge train, the merge bot's staging push, a schedule or a dispatch of `main` that names no job, less those tagged `merge-group-excluded` on all but a schedule; the named job's class on a dispatch that names one; and the tests tagged `release-comparison` on a release dispatch.
Every route leaves out the tests tagged `ci-shared-image` or `graph-audit`, and Bazel's test cache answers each cacheable test whose inputs did not change.
A pull request also leaves out the reached tests whose timeout is long or eternal, those tagged `external` and those that read the listener image, which the merge group or the train runs ([the pull-request selection](../../.github/ci-notes/ci-job-targets.md#the-pull-request-selection)).
A test's tags give its class: `browser`, then `x86_64`, and arm64 for a test with neither; the job `test-<class>` runs the class's tests, spread over its legs.
What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
A test runs under its own `HOME`.
A cacheable test under `--config=ci` starts with a fixed `PATH` and declares the managed programs it runs in `tools`.
The launcher reserves managed program names so that a missing declaration fails even when the runner has that program installed.
The test wrapper then puts the declared runfiles first on `PATH`.
`LEGION_PLATFORM` keys the system programs permitted outside the declared tools.
An external test can inherit the caller's `PATH`, since Bazel does not reuse its result.
In a developer run, the launcher removes directories of mise shims because the shims would read the caller's configuration from the sandbox and refuse it.
Before it changes `PATH`, the launcher exports the end of the test's Bazel timeout, `LEGION_TEST_END` in epoch seconds, where no value is set yet ([What a Bun test's waits end by under Bazel](#what-a-bun-tests-waits-end-by-under-bazel)).

Go package builds run the standard vet analyzers through rules_go's `nogo` validation; non-race builds also apply Envoy's code rules to the Envoy module.
The supplemental vet tests, such as `//packages/envoy:go_vet_linux` and `//packages/envoy:code_rules_vet`, fail on findings from the package builds for their platform and build tags.
`//packages/envoy:code_rules_vet_tag_sets` checks that the configured tag sets cover the Linux builds reported by `.github/scripts/go_build_tags.py`.
Each Bazel package that holds a Go file, in its own directory or in a subdirectory with no `BUILD.bazel`, or a `go_sleeps.txt`, has a `small` test `:go_sleep_test` (`packages/envoy/internal/lint/testsleep/defs.bzl`), which runs the sleep rule of the Go tests over the package's test files, whatever their build tags and module, against the package's own `go_sleeps.txt`, the list of the real-clock sleeps that stay, beside its `BUILD.bazel`; a change that removes sleeps runs `sleeplist prune -root <checkout>` (`packages/envoy/internal/lint/testsleep/sleeplist`), which lowers or deletes their lines, and commits the lists it rewrote; `//packages/envoy/internal/lint/testsleep:testsleep_test` holds every list (`//:go_sleeps_tree`) and `seed.txt` to their form and to the lists and seed at `LEGION_BASE_SHA` (pass `--repo_env=LEGION_BASE_SHA=<commit>`), ends its result with the base state and each category's lines and sleeps at the base and the head, and with no base judges the lists against the seed alone.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
the target `//:gazelle_test` fails on drift, and `.github/scripts/graph-checks.sh` runs `bazel/test-inventory.sh` once in each run that selects tests.
Every package calls `all_files()` in `bazel/go/defs.bzl` to declare its own files.
Gazelle's Go rules call it; hand-written BUILD files call it directly.
A target that reads a directory tree uses a flat group declared with `workspace_sources()` at the tree's root.
The group joins only the per-package filegroups for the files it reads.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
A Go test's default `test_files` are the package's `.go` files and the files under its `testdata/` directory (`bazel/go/defs.bzl`).
Declare any other file the test opens, such as an adjacent extract or the package's `BUILD.bazel`, in that target's `data`.
An edit to an undeclared file does not invalidate the test; an edit to the test's own attributes, such as its arguments, dependencies or data, still does.
One that lists the directory it runs in lists only the files it reads (`filepath.Glob("*.go")` for its Go files, which `test_files` holds), since a listing of everything would see fewer files there and could pass having read less.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that reads the source files of a package of another module names its import path in `external_importpaths` of a `go_srcs` whose deps build with it, and finds the files through `$(rlocationpaths)` in its `env`, so it reads no module cache.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
A test that needs a build of this repository's Go code that no `go_binary` gives (one with files edited, say) takes it as data from a build action, not by running `go` itself: build it once in an action from a `go_source_tree` (`bazel/go/srcs.bzl`) with the declared SDK and `@go_module_proxy`, as `dispatch_next_release_build` (`packages/envoy/scripts/defs.bzl`) builds release N+1 for `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`.
`//packages/daemon/cmd/legion:legion_test` takes its standalone commands and compiled Git stand-ins as `go_binary` runfiles, so the test runs no `go build`.
For a direct `go test` of a case that starts one of these programs, set the matching `LEGION_TEST_FIXTURE_*` variable from the rule's `env` to the absolute path of the built executable.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

## How many tests an edit reruns

A change to a package's Go code reruns every non-manual test that depends on the package's library.
Two commands count those tests and their measured seconds, with `L` the package's label pattern, such as `//packages/envoy/internal/dispatch/api:*`:

```sh
bazel query --keep_going --output=label 'let t = kind(".*_test rule", rdeps(//..., kind(go_library, L))) in $t except attr(tags, "\bmanual\b", $t)' > labels.txt
(cd tools && go run ./bazelci/cmd/test-times reach --labels ../labels.txt --times ../.github/ci/test-times.json)
```

`reach` prints `targets=<n> measured=<m> seconds=<s>`, where `s` sums the `uncached_seconds` of `.github/ci/test-times.json` over the targets it holds a row for, then one `UNMEASURED <label>` line for each target it holds none for.
A labels file with no label prints `UNKNOWN` and exits 2: a query that loaded too little reaches no target, and a count of 0 is no measurement.
The query loads every package of the tree, the browser tests' Playwright repository among them.
Where that repository cannot load, as on a host without Chrome's libraries, Bazel prints the errors, warns that the results may be inaccurate, and exits 3.
So run the query where the repository loads, as in CI's browser image, and count its labels only after it exits 0.

## Optional servers for a target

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

## What a test's deadline does when it passes

A target with a `deadline` runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
Its bounds come in this order, so a Go test that hangs inside `m.Run` prints every goroutine's stack before anything kills it:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up 30 s before go test's alarm, naming what it waited for.

2. Go test's alarm (`-test.timeout`) panics the binary with every goroutine's stack at the end of `deadline.sh`'s budget, 5 s before its TERM.
   `deadline.sh` exports that budget as `TEST_TIMEOUT` (at least 1 s), which rules_go makes the binary's `-test.timeout`, and its end, in epoch seconds, as `LEGION_DEADLINE_END`.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `testnats.Main`, `cmdtest.Main`).
   `testwait.Run` shortens `-test.timeout` to what is left until `LEGION_DEADLINE_END`.
   Bazel's `testmainrun` analyzer rejects other uses of `(*testing.M).Run` in each package it compiles, including race builds.

3. `deadline.sh` sends the run's process group TERM at the deadline.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.

4. KILL ends the run 30 s after the TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs a watchdog that prints every goroutine's stack 2 s past `LEGION_DEADLINE_END`, 3 s before the TERM, after a line that starts `testwait: the test binary still runs`, and leaves the binary running on to the TERM.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up 30 s before the `-timeout` deadline counted from the process's start, naming what it waited for.

## What a Bun test's waits end by under Bazel

`bazel/bun/runner.sh` exports `LEGION_BUN_BUDGET_END_MS`, the end of the test's budget in epoch milliseconds: the end of the test's Bazel timeout less a margin of 5 s, or `deadline.sh`'s `LEGION_DEADLINE_END` where that is earlier.
A `TEST_TIMEOUT`, `LEGION_DEADLINE_END` or `LEGION_TEST_END` that is not whole digits fails the test with exit 2 and a line that names the variable and its value: only Bazel, `deadline.sh` and `test-path.sh` write them.
The end of the timeout is `LEGION_TEST_END`, epoch seconds that `bazel/sh/test-path.sh` (`.bazelrc`'s `--run_under`, the first process of every test) exports where no value is set yet: its start plus Bazel's own `TEST_TIMEOUT`, which rules_itest's svcinit later lowers for a service test by the seconds its servers took to start.
Where that value is empty, the runner counts `TEST_TIMEOUT` from its own start, before its copy, its install and `$BUN_RUNNER_BEFORE`.
It exports the end once, so `bun test`, a script's `bun test` and each `--parallel` worker read one moment.
Each wait of `@legion/test-fixtures/wait`, and `turnsUntil`, ends at the earlier of that end and its row's guard less the guard's margin, and its failure names which of the two it was ([A Bun test waits for its fact, and its command sets its one guard](a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)).
A guard that a row sets after `jest.useFakeTimers()` arms its alarm from the fake clock's reading, so that alarm can come after the row's guard; the end of the budget, armed on the real clock, still ends the wait.
Bazel's TERM at `TEST_TIMEOUT` ends a run as a `TIMEOUT` that names no wait, and a small target has 60 s under CI's `--test_timeout=60,300,900,4200`, much less than a guard of several minutes.
The removal of a temporary directory (`@legion/test-fixtures/temporary-directories`), which runs in a hook of no limit, is killed at that end too, and its hook fails naming the directories; a removal that would start after that end does not run, and its hook says so.
Under the row-deadline preload a row still running 1 s after that end fails by its name, whatever it waits on; that second gives a wait that races the end the time to fail first, in its own words.
A row that starts after that end fails at once.
A row blocked in a synchronous call (a `spawnSync` with no timeout, `Atomics.wait`, a loop that never yields) holds Bun's event loop, so nothing in the process can end it, and Bazel's TERM still ends the run as a `TIMEOUT`.

## Tests that start containers

A test that starts containers is tagged `requires-docker` and names each image it starts in `images`: an `oci_load` target of `//bazel/images`, which loads the image `bazel/images/images.MODULE.bazel` (which `MODULE.bazel` includes) pulls by digest (rules_oci's `oci.pull` of the copy `.github/ci-images.yaml` holds) under the tag `bazel/images/tags.bzl` gives it, that row's tag.
A loader and its pull are added with the first test that starts the image; `.github/scripts/check-ci-images.sh` holds each pull's digest and each loader's tag to their row.
`go_test`, `go_test_part`, `go_tagged_test`, `bun_test`, `with_tools_test` and `tool_harness_test` take `images`; a part starts its base's images unless it names its own, and `images = []` starts none.
A `go_test_part` with `deadline = 0` loads none, so it is refused images, its base's included; one with `shared = True` loads them under its own wrapper.
The target runs `bazel/tools/with-tools.sh`, which runs each loader (a `docker load`) before the test, so the image's bytes are inputs of the test's key: the test runs in the sandbox with `requires-network` and no `external`, and Bazel reuses its result until a digest or another input changes.
The test starts each image by its tag, which its target passes in `env` from `IMAGE_TAGS` (`LEGION_TEST_PG_IMAGE` for `packages/envoy/internal/testpg`, `LEGION_TEST_NATS_IMAGE` for `packages/envoy-client`), never by its digest: a loaded tarball records no registry digest, so a digest makes Docker pull.
Testcontainers' reaper is off (`TESTCONTAINERS_RYUK_DISABLED=true`), since its own image would be one more pull.
A file the test gives a container goes in by `docker cp` (Testcontainers' copy to a container), not by a bind mount: the daemon reads a mount's source on its own host, where the sandbox's `/tmp` is not.
`requires-docker` takes none of `block-network`, `local` and `no-sandbox`; a Go service owner (`services`) may take images, and then runs in the runner's network namespace rather than under `block-network`, while a `harness_test` or `bun_test` owner takes none, since its runner loads none; each of `images` is a loader of `bazel/images/tags.bzl`; and no `env` value may be the tag of a loader the test's `images` do not name, since the requires-docker tests of a job share one image store, where another target's image may already be.
`docker_refusal` in `bazel/sh/defs.bzl` gives each refusal, and `bazel/go/testdata/wrapped/contract.bzl` holds the macros to them.

In CI, `setup-bazel` starts a Docker for these tests in each test leg whose selection holds a requires-docker test (`.github/actions/setup-bazel/test-docker.sh`, `.github/ci-notes/ci-caches.md#the-sandbox`).
That Docker cannot pull; its containers reach no address outside its own networks, the runner included, also when one runs on the runner's own network (`NetworkMode: host`), since every container is in a cgroup the rules close as they close the test's; and the test, which joins a cgroup of that script's, reaches that Docker's networks, where every container of the job's requires-docker tests is, and, on loopback, TCP ports of the local port range alone: the range Docker publishes from, and also where any other loopback listener of that range answers (another requires-docker test's containers, a container the job's own Docker published on a port it picked, the Bazel server's command port, the rules_itest services of tests running at the same time).
A container may bind-mount a path of the runner, but to the test Docker the job Docker's socket is `/dev/null` and `/run/containerd` an empty directory, so such a mount gives no socket of the job's Docker or containerd; any other mounted file is in no key.
The job's servers on fixed loopback ports (its Postgres on 5432, NATS on 4222, the remote cache on 9092 and 9093) and the resolver are closed to it: a requires-docker test that runs a server of its own on loopback binds port 0.
A requires-docker test in a CI job without that Docker fails.
On a developer machine the test reaches the machine's own Docker (`DOCKER_HOST` where set), which nothing closes, so a pass there proves less than CI's.
A test that starts NATS through `packages/envoy-client/test/nats-server.ts` (`//packages/envoy-client:bun_test`, and the reply-grant rows of `claude-envoy` and `pi-envoy`) runs the server on the Docker daemon's network (`--network host`), so it needs a Docker that shares the test's network namespace: CI's test Docker, the job's own Docker, or a rootful Docker on the same Linux machine, as the dev boxes have.
With a rootless Docker, Docker Desktop, or a developer container on the host's Docker socket, the start fails and its error names that namespace.
rules_oci fetches the images with the credentials in `~/.docker/config.json`: a stale ghcr.io credential there fails the fetch with HTTP 403, and `DOCKER_CONFIG=$(mktemp -d) bazel test ...` fetches them anonymously, as the copies are public.
`//packages/envoy/internal/dockercanary:dockercanary_test` is the canary of the contract: the declared image starts, an undeclared one cannot, neither the test nor a container of it, bridged or on the runner's network, reaches the internet, a resolver, the job's loopback servers or the runner, and a container that mounts the job Docker's socket finds none; each refused reach stands beside one by the same means that must succeed.
Its subject is the runner, not the tree, so CI runs it as the step right after the test Docker starts, in each leg whose selection holds a requires-docker test (`.github/workflows/ci.yaml`, "Check the test Docker's contract"): it is tagged `external`, so no cache serves it, `ci-step`, so no leg's selection holds it, and `manual`, so no wildcard runs it on a machine without CI's test Docker.

## Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes the test `name`: an `sh_test` that runs `bazel/tools/with-tools.sh`, which resolves the named tools' runfiles and then execs `test`, the wrapped test's executable, with the wrapper's `args`.
The wrapped test is in the wrapper's `data`, so its runfiles are the wrapper's; the wrapper carries the tags, `size`, `timeout`, `env` and `env_inherit` the test runs with, and the tools' data and env (`tool_attributes(names)`).
`exec` keeps the process's environment, standard output and working directory, so the wrapped test writes the `test.log` and the `XML_OUTPUT_FILE` that Bazel reads for the wrapper.
It is a target of its own, not the `--run_under` program above, which runs around every test, this wrapper included.
The Go `go_test`, `go_test_part` and `go_tagged_test` macros accept `tools = [...]`, and so do the Bun `bun_test` and `bun_script_test` (`bazel/bun/defs.bzl`), which then run `bazel/bun/runner.sh` under `with-tools.sh` with the target's deadline around both.
Tools, a deadline, a database-skip check and a build tag compose around one inner Go test.
With tools and a check, the runner invokes `deadline.sh` → `with-tools.sh` → `wrapper.sh` → the inner binary, then the check; the deadline bounds tool setup, the binary and the check together.
Without a deadline or tools, their runner is omitted.
A memory cap composes too: `race_memory_limit_kb`, in kB, of `go_test` and `go_test_part` has `with-tools.sh` run what it would exec under `bazel/tools/race_memory.py` (`deadline.sh` → `with-tools.sh` → `race_memory.py` → `wrapper.sh` → the inner binary), which fails the test when the largest process of its tree passes the cap, also when every test passed, and names that peak.
`with-tools.sh` starts the sampler as `python3 -I -S -B`, so the sampler imports only the standard library, not from the checkout directory that its runfile resolves to, a site directory or a directory that a `PYTHON*` variable names, while the test it runs still gets the whole environment.
The cap is in the test's environment, so in its key; with `services`, the servers are svcinit's children, outside the tree the sampler reads, and the cap reaches the test through rules_itest's `<name>.env.json` (`<name>_service.env.json` under a deadline), as the rest of a service test's `env` does.
A part takes no cap from its base.
A wrapped inner carries `ci-inner` and `manual`, so graph selection and wildcards do not run it alone.
Run attributes belong to the public test; the inner also keeps the original user's `env`, its arguments, data, build constraints and visibility for source collectors.
The public test sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
A `go_test_part` reads build attributes and the user's `env` from `<of>_inner`, not the parent's generated tool variables; it takes its other run attributes and tags from `of`.
When `data` is omitted, a part takes the data of its base go_test; explicit `data` replaces it, with the package's `test_files` and `//:bazel_pins` added.
Tool activation is per target; each part runs only the tools it names.
A browser or shell suite can call `with_tools_test` itself; `tool_harness_test(name, src, tools)` runs a shell harness as `harness_test` does (`bazel/sh/harness.sh`, in a copy of the runfiles' main tree, or with `checkout = True` and the tag `no-sandbox`, `bazel/sh/checkout.sh`, from the checkout) under the wrapper, and `tool_step_test(name, command, tools)` runs a job's step as `step_test` does (`bazel/sh/checkout.sh`, from the checkout) under the wrapper.
`with_tools_test` takes `services` through `deadline_test`'s service path (`bazel/sh/defs.bzl`): the wrapper then runs as `<name>_run`, the test of a `service_test`, and the deadline bounds the servers' startup and cleanup too.
The tool names are the keys of `TOOLS` in `bazel/tools/defs.bzl`: each entry names the labels the wrapper puts first on `PATH` (`path`), the variables it sets to a runfile or to its directory (`files`, `dirs`), and the tool's other runfiles (`data`), and the comment above it says what the tool is.
`bazel/tools/tools.MODULE.bazel` fetches the pinned tools declared below.
`node` puts the pinned Node.js distribution first on `PATH`.
Its `npm` and `npx` run from the same distribution.
A tool whose `linux_tool` in `bazel/tools/BUILD.bazel` passes `arm64 = False` is declared for linux x86_64 alone (for `omp`, the pinned release's only Linux archive is linux-x64): a test that names one is incompatible with arm64 and must also carry the `x86_64` tag, which sends it to an x86_64 leg.
`pyyaml` is one repository for both CPU types, since PyYAML is pure Python: the wrapper sets `PYTHONPATH` to the directory that holds its pinned `yaml` package, so the runner's `python3` imports that and no host copy, and its control checks that import.
A test whose code runs `import yaml`, itself or through a script or module it runs, names `pyyaml` (in `tools` of `tool_harness_test`, `tool_step_test`, `bun_test` or a Go test macro).
A script that sets `PYTHONPATH` keeps the caller's after its own (`PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH}`), and a program that starts a child with an environment of its own (`env -i`, a Go `cmd.Env`, a Bun `env`) passes `PYTHONPATH` on: otherwise that import reads the host's PyYAML, and fails only on a host that has none.
`//bazel/tools:tool_<name>_test` is the control of each tool `bazel/tools/BUILD.bazel` gives one: under the wrapper, its name answers to the declared runfile and prints the pinned release.
These tools are not repositories of `bazel/ci_tools.bzl`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

- `//packages/daemon/internal/workspace:workspace_userns_test` runs `TestVirtualWorkspaceOf` with the checksum-pinned Debian Bubblewrap package from `bazel/deb/packages.lock.json`.
  The test executes its `LEGION_TEST_BWRAP` runfile under `TEST_SRCDIR`, not a program from `PATH`.
  The package is unpacked without an installation script or sysctl changes.
  The target keeps the default Bazel sandbox.
  A refusal to create the test's namespaces fails the test.

- `bun_checkout` declares `//:bun_install_inputs` and `@bun_checkout//:install`, an archive of the existing frozen, script-free `@bun_deps` install, with sorted members and fixed mtimes and owners, its member list and SHA-256.
  After Bun installs into the private `@bun_deps` tree, its creator completes missing bin links of dependencies in a dependency cycle, peers or not, from the resolved package links and their `bin` metadata.
  It preserves existing links and refuses ambiguous providers instead of resolving dependency versions again.
  Archive creation and verification never repair the input tree.
  The wrapper runs `bazel/tools/bun-checkout.sh`, which publishes missing dependency trees under a checkout-specific lock and verifies every installed tree against that archive before executing the test.
  Verification includes file bytes, links, extra entries and modes, except the directory setgid bit inherited from some build volumes.
  It still detects executable-bit changes and setgid changes on regular files.
  A stale or modified developer install is refused, not trusted or overwritten.
  A workflow whose earlier steps read `node_modules` runs the same publisher first: `bazel run //bazel/tools:publish_bun_checkout` publishes the same archive into the checkout the command runs from, and refuses as the wrapper does.
  The checkout is read-only inside the sandbox, so only a target outside it publishes there; a sandboxed test that runs what a Bun build writes takes that output as a build input instead: `bun_build` (`bazel/bun/defs.bzl`) for a package script, `bun_output` for a command that writes outside the checkout, as `//packages/pi-envoy:release`, `//packages/pi-legion:release` and `//packages/claude-envoy:plugin` do.
  A `bun_output` names in `tools` the programs of this repository's pins its command runs, which it puts first on the command's `PATH` under their own names: the two plugin packs name `//bazel/tools:jq`, so they rewrite the manifest with the pinned jq, not the host's.

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  It also declares `//:go_work`, the workspace and module files its go reads; a target that runs it also declares its source inputs.
  Its modules come from `@go_module_proxy//:proxy` alone (`bazel/go/module_proxy.bzl`): the modules `go.work` and each module's `go.sum` name, downloaded and verified by go in a build action keyed on those files.
  The wrapper sets `GOPROXY=file://` that tree, `GOSUMDB=off` (its bytes are those `go.sum` pins), `GOTOOLCHAIN=local`, `GOFLAGS=-modcacherw`, and `GOMODCACHE`, `GOCACHE` and `GOPATH` under the test's `TEST_TMPDIR`, so a module the tree lacks fails to download instead of reaching the network or the runner's caches.
  The declared go's caches are the test's own, so each run compiles what it builds from nothing.
  A Go test that type-checks source needs no go command for the types of what that source imports: it names a `go_export_data` instead (below).

- `go_module_graph` is `go` with the offline tree `@go_module_proxy_graph//:proxy` as its module source.
  It includes `go mod download all` at the root, in the worker image's workspace and in each module, plus what `go mod tidy -diff` and `go work sync` fetch over `//bazel/go:workspace_import_skeleton`.
  The skeleton uses only `.go` files, including tests, and `go.mod` files, including nested module boundaries.
  `bazel test //bazel/go:check_go_work_sum` checks the root and worker image workspace checksums, whether `go work sync` would change any used module's `go.mod`, and whether `GOWORK=off go mod tidy -diff` would change a used module that commits a `go.sum`.
  An edit below a file's imports does not invalidate its result.
  It and `go` both set the proxy's variable, so a target names one of them.

- `gofmt` declares `//bazel/tools:gofmt`, built from the source of the SDK `go.work` selects (`bazel/go/sdk_command.bzl`), which a formatting check runs in place of the runner's gofmt.

- `patch` and `tar` declare Ubuntu 24.04's `patch` and `tar` (`bazel/deb/packages.lock.json`, unpacked by `bazel/deb/repositories.bzl` as the PostgreSQL clients are), in place of the runner image's copies, which differ between images.
  `bun_checkout` holds `tar` too, since its publisher extracts and archives the install with it.

- `playwright_chromium` declares Playwright's Chromium for the Playwright of `bun.lock`, as `playwright install chromium` lays it out: Chrome for Testing, which `chromium.executablePath()` names, its headless shell, which Playwright launches for a headless page, and ffmpeg, which records a page's video, each at the revision that Playwright names.
  The module extension in `bazel/chromium.bzl` pins both Chromium archives and ffmpeg by SHA-256.
  Bazel fetches them from Playwright's download hosts or Chrome for Testing.
  The wrapper sets `PLAYWRIGHT_BROWSERS_PATH` to the repository's root, so Playwright launches the declared browser and downloads nothing.
  Bazel also fetches the Debian libraries and fonts in `bazel/chromium-runtime.lock.json` by SHA-256.
  The Chromium launchers use those runfiles without changing what other test processes load.
  Fetching the repository needs no libraries or fonts from the build machine.
  To run Chromium, the machine still supplies Linux and its glibc loader and runtime.
  It has an x86_64 build alone, so a test that names it carries the `x86_64` tag; the Dispatch browser targets that run Playwright on the host through `bazel/bun/runner.sh` name it (`packages/dispatch/BUILD.bazel#_HOST_BROWSER_TOOLS`).

- `playwright_firefox` and `playwright_webkit` declare Playwright's Firefox and WebKit for the Playwright of `bun.lock`, as `playwright install firefox` and `playwright install webkit` lay them out, each with the ffmpeg that records a page's video, at the revisions that Playwright names.
  The `firefox` and `webkit` module extensions in `bazel/chromium.bzl` pin each archive by SHA-256, with the Debian libraries and fonts of `bazel/firefox-runtime.lock.json` and `bazel/webkit-runtime.lock.json`, as for `playwright_chromium`.
  Each lock holds the packages whose files the browser loaded or read in a traced launch that rendered text and a canvas, typed keys and recorded video.
  For a headless page Playwright's `pw_run.sh` runs WebKit's WPE MiniBrowser, whose own launcher script sets its library path; the repository makes that script keep the declared directories after its own.
  Each has an x86_64 build alone, so a test that names one carries the `x86_64` tag.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

- `postgresql_server` declares the checksum-pinned PostgreSQL 18 server tree of `//bazel/postgres` (`bazel/postgres/extensions.bzl`: PostgreSQL 18.7 with pgvector and pg_textsearch merged in), for a test that starts its own server, as the launcher's `TestPGDisk` tests do.
  The wrapper puts the tree's `bin/` first on `PATH` and sets `PGBIN` to it, and the tree is in the test's data, so its files are inputs of the test's key.
  It and `postgresql` each set `PGBIN`, so a target names one of them: `tool_attributes` refuses a target that names both.

- `source_tree` declares no file: the wrapper copies the target's declared files out of the runfiles' main tree, links dereferenced, into `$TEST_TMPDIR/checkout` and names it `LEGION_TEST_CHECKOUT`, which `testcheckout.Find` and `bazel/sh/checkout.sh` read in place of the live checkout, so a go command builds, lists or vets there what the target declares and nothing else.

- `source_tree_git` is `source_tree` with the tree made a git repository of one commit, with a fixed author, committer and date, for a test that stamps a build with the checkout's `HEAD` or reads its git status.

- `tmux` declares Ubuntu 24.04's tmux, the build the runner images install, with the libevent, libutempter and libtinfo it links: locked packages of `bazel/deb/packages.lock.json`, unpacked as `postgresql`'s are, with the same `host-runtime.json` of the host libraries it loads.
  libtinfo is among them because tmux needs the symbol version of Ubuntu's ncurses 6.4 (`NCURSES6_TINFO_6.4.current`), which another image's libtinfo lacks: on the Debian 13 legion-remote-test image, the host's libtinfo made `tmux -V` fail.
  The wrapper puts its `bin/tmux`, which names those libraries, first on `PATH` and in `LEGION_TEST_TMUX`, the variable pi-envoy's tmux place test reads its tmux from; tmux publishes no binary of its own.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles and puts the declared tools' directories ahead of the host's on `PATH` before it executes the test.
`with_tools_test` drops from a target's `env_inherit` each variable its tools set, since Bazel gives an inherited variable the client's value over `env`: a part that names `omp` and inherits `LEGION_TEST_OMP` from its base still gets the declared runfile where CI's leg sets that variable.
Tool declaration alone does not install or start a service.
`--config=ci` gives cacheable tests a fixed system path.
`bazel/sh/test-path.sh` prevents managed tool names from resolving to a runner copy.
A target that needs one of those tools declares it in `tools`; the wrapper puts its runfile ahead of the refusal.
An `external` test can inherit the caller's path because Bazel does not reuse its result.
`.bazelrc`'s `ci` config forwards `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` as test inputs, in the versioned canonical encoding described in `.github/ci-notes/ci-caches.md`.
The test leg's service step writes them for a container job's own container (test-browser's image and options), and for no job service, into a frozen runtime rc file.
Both ordinary and fresh test invocations read that file's `test:ci --test_env=NAME=value` lines with `--config=ci`.
A target whose `env_inherit` names a service key takes the client's value over the file's, so targets must not inherit those keys.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

The Go macros, shell `harness_test` and `step_test`, and `with_tools_test` accept the per-target `cacheable` opt-out of the `external` that `no-sandbox` or `local` adds.
The full-lane browser shards and the machine watch's harness (`//.github/scripts:disk_watch_test`) use it; it never lifts the `external` of a target tagged `requires-network`.
An opt-out requires declared inputs and target-owned services where the test uses services.
The job's server URLs and the directory of its Postgres's test connection budget (`bazel/go/services.bzl#JOB_URLS`) reach an `external` target without its own services: `go_test`, `go_test_part`, `harness_test`, `step_test`, `bun_test` and `bun_script_test` add them to its `env_inherit`.
A Go target tagged `no-test-services` takes none.
Neither `.bazelrc` nor a configuration's flags pass them to a test.
Neither a test's duration nor a comparison of its own results decides whether its result is reused (`.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence`).
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.

## Benchmarks a gate reads

A verification check can compare measurements from named Go benchmarks, as INFRA-7430 does.
Run the document package's benchmarks on demand:

```sh
go test -run '^$' -bench . -benchtime=1x ./packages/envoy/internal/dispatch/pmdoc
```

## Compiled types for a test that type-checks Go source

A Go test that type-checks a package's source (a census of calls, a guard over every package of a module) reads the types of what that source imports from the compiler's export data.
Under `go test` it asks `go list -deps -export`, which compiles each package the test binary's build did not; under Bazel that is a declared go with an empty cache, a compile of every dependency on each run.
`go_export_data(name, deps)` in `//bazel/go:export_data.bzl` names the export data rules_go's own compile already wrote for `deps` (go_library, go_binary or go_test targets) and everything they import, and the standard library's archives, as runfiles, with a manifest of them by import path, the target's one output.
The test names the target in its `data` and the manifest in `LEGION_TEST_GO_EXPORT_DATA = "$(rlocationpath :<name>)"` (`env`), and runs no go command:

```starlark
go_test(
    name = "census_test",
    data = [":census_export_data"],
    env = {"LEGION_TEST_GO_EXPORT_DATA": "$(rlocationpath :census_export_data)"},
    ...
)

go_export_data(
    name = "census_export_data",
    testonly = True,
    deps = [":census", "//packages/daemon/internal/workflow"],
)
```

`packages/daemon/internal/testtypes` reads it: `CompiledDependencies(importPath)` and `CompiledDependenciesOf(importPaths...)` give a `go/importer` lookup over it, `Dependencies(importPath)` the import paths it holds, and under `go test`, where the variable is unset, the same functions ask the go command.
`CheckPackage` and `CheckPackages` type-check source against that lookup (`CheckPackages` a set of packages, each the others' own, with an overlay, as `go/packages` loads them), and `ModulePackages` lists a module's packages as `go list ./...` does.
The deps name the packages the test type-checks against; a package its source imports that no dep reaches fails the test, naming it.
The source itself is read from the checkout (`packages/envoy/testcheckout`), so the target's `data` also names it (the package's `all_files`, a `go_srcs`, a tree).
