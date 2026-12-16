# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

CI chooses its tests from the Bazel graph alone; no other list of targets exists.
The `targets` job of `.github/workflows/ci.yaml` runs `.github/scripts/ci-targets/targets.py`, which selects on a pull request the tests bazel-diff finds the change reaches (every test where the change edits a file a run of `ci.yaml` executes, or an option line of `.bazelrc`), and every test on a merge group, the merge train, a schedule or a dispatch of `main`, less those tagged `merge-group-excluded` on all but a schedule; Bazel's test cache answers each cacheable test whose inputs did not change.
A test's tags give its class: `browser`, then `x86_64`, and arm64 for a test with neither; the job `test-<class>` runs the class's tests, spread over its legs.
A pull request leaves out the tests tagged `slow` or `merge-group-placement`.
A test carries `slow` only when `.github/ci/test-times.json` measures its uncached time above 600 s, and the `targets` job refuses the tag on any other test; `merge-group-placement` keeps work such as the full browser shards on merge groups whatever its time.
What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
The envoy-go legs and the document service's race legs still run natively, in the jobs `envoy-go-legs` and `envoy-go-race-docs`; no run selects a Bazel target tagged `native-envoy-go`, every test of which one of those jobs runs.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
the target `//:gazelle_test` fails on drift, and `.github/scripts/graph-checks.sh` runs `bazel/test-inventory.sh` once in each run that selects tests.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

## Optional servers for a target

`go_test`, `harness_test` and `deadline_test` (and so `with_tools_test`, which passes it on) accept `services = ["postgres"]`, `["postgres_pg_stat"]`, `["seaweedfs"]`, `["nats"]`, `["nats_jetstream"]` or `["nats_jetstream_pool"]`, including combinations; `go_test` and `deadline_test` also take `job_services`, the services whose servers the job runs and the target reads besides.
`bazel/go/services.bzl` maps each name to its server and the environment variables its tests read.
The macros wrap an opted-in target in a `rules_itest` `service_test`.
They wait for its health checks before the test starts and stop its servers when the target ends.

For a Go target, the service wrapper runs `<name>_run`, which runs the Go test `<name>_inner`; both inner targets are manual, and the Go test also carries `ci-inner`.
A deadline makes the public target a timed wrapper around `<name>_service`, bounding service startup, the test and cleanup.
Tools and checks compose with services; `services` defaults to empty.
A `go_test_part` inherits its base's services unless it selects its own.

The wrapper drops the target's `no-sandbox`, `requires-network` and `local` and runs in the sandbox; unless the target also reads a job's server (`job_services`), it is tagged `block-network`, so under linux-sandbox its tests reach only the servers it started, on a loopback of their own.
`.bazelrc` disables network access by default for sandboxed build and test actions; an action that reads a job's server or another network input needs `requires-network`.
This requires a sandbox implementation that isolates the network, such as CI's linux-sandbox; processwrapper-sandbox does not enforce it.
Under gVisor, such as a build-cluster pod, a linux-sandbox action that gets a network namespace of its own fails (`"ioctl": Inappropriate ioctl for device`): gVisor refuses the loopback ioctl that namespace needs.
`.bazelrc` gives every action without `requires-network` such a namespace, so there add `build --sandbox_default_allow_network` to `~/.bazelrc`, which Bazel reads after the workspace's `.bazelrc`.
An action tagged `block-network`, which every target that names `services` is, still gets the namespace with that line, so run those targets on a host whose kernel gives linux-sandbox its namespaces.
Every CI job that builds or tests runs its sandboxed actions under linux-sandbox, a container job's included, and refuses to run without it: `setup-bazel` adds the option lines of `.github/actions/setup-bazel/sandbox.bazelrc` to `~/.bazelrc` once it has a user namespace (`.github/ci-notes/ci-caches.md#the-sandbox`).
`--config=ci` pins no sandbox, so it runs on machines without that CI sandbox configuration.
`bazel --bazelrc=.github/actions/setup-bazel/sandbox.bazelrc test --config=ci //tools/testservices/sandboxcanary:sandboxcanary_test` runs the canary under CI's sandbox options; it is tagged `manual` so that no wildcard runs it, those options stop Bazel at its start on a machine without unprivileged user namespaces (macOS, a host that restricts them), and without them, since they block the host's sockets inside the sandbox, the canary fails on a host that has those sockets.
A service owner that reads no job's server carries `block-network`, and reuses results like any other test unless it is tagged `external`, `no-sandbox`, `requires-network` or `local`: a sandbox exit keeps it `external`, which `cacheable` lifts only for `no-sandbox` and `local`.
One that also reads a job's server names it in `job_services`, carries `job-service=<name>`, receives `requires-network` and stays `external`.
Any target that uses `no-sandbox`, `requires-network` or `local` is also external by default.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 16 and PgBouncer archives.
The PostgreSQL 18 service starts with pinned `en_US.utf8` and `C.utf8` locale data, lists only those locales when it initializes its catalog, and uses the pinned UTC timezone.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either opt-in, `tests3` keeps its container route.

## Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes the test `name`: an `sh_test` that runs `bazel/tools/with-tools.sh`, which resolves the named tools' runfiles and then execs `test`, the wrapped test's executable, with the wrapper's `args`.
The wrapped test is in the wrapper's `data`, so its runfiles are the wrapper's; the wrapper carries the tags, `size`, `timeout`, `env` and `env_inherit` the test runs with, and the tools' data and env (`tool_attributes(names)`).
`exec` keeps the process's environment, standard output and working directory, so the wrapped test writes the `test.log` and the `XML_OUTPUT_FILE` that Bazel reads for the wrapper.
There is no `--run_under` wrapper.
The Go `go_test`, `go_test_part` and `go_tagged_test` macros accept `tools = [...]`.
Tools, a deadline, a database-skip check and a build tag compose around one inner Go test.
With tools and a check, the runner invokes `deadline.sh` → `with-tools.sh` → `wrapper.sh` → the inner binary, then the check; the deadline bounds tool setup, the binary and the check together.
Without a deadline or tools, their runner is omitted.
A wrapped inner carries `ci-inner` and `manual`, so graph selection and wildcards do not run it alone.
Run attributes belong to the public test; the inner also keeps the original user's `env`, its arguments, data, build constraints and visibility for source collectors.
The public test sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
A `go_test_part` reads build attributes and the user's `env` from `<of>_inner`, not the parent's generated tool variables; it takes its other run attributes and tags from `of`, except `daily-compare`, which is each target's own.
When `data` is omitted, a part takes the data of its base go_test; explicit `data` replaces it, with the package's `all_files` and `//:bazel_pins` added.
Tool activation is per target; each part runs only the tools it names.
A browser or shell suite can call `with_tools_test` itself; `tool_harness_test(name, src, tools)` runs a shell harness as `harness_test` does (`bazel/sh/harness.sh`, in a copy of the runfiles' main tree) under the wrapper.
`with_tools_test` takes `services` through `deadline_test`'s service path (`bazel/sh/defs.bzl`): the wrapper then runs as `<name>_run`, the test of a `service_test`, and the deadline bounds the servers' startup and cleanup too.
The tool names are `actionlint`, `bazel`, `bun`, `bun_checkout`, `changie`, `claude`, `codex`, `crane`, `docker_compose_2_12_2`, `go`, `helm`, `jj`, `jq`, `lean`, `nats_servers`, `omp`, `postgresql`, `postgresql_server`, `pulumi`, `quint`, `shellcheck`, `squawk` and `uv`.
Each but `bun`, `bun_checkout`, `go`, `postgresql` and `postgresql_server` (described below) is a repository `MODULE.bazel` fetches and holds to a digest a file of this repository pins (`bazel/ci_tools.bzl`: a row of `.github/ci-tools.yaml`, `.omp-pin` with the worker image's `ARG OMP_SHA256`, or `.claude-code-pin` and `.codex-pin` with the npm integrity), one for each CPU type, which `bazel/tools/BUILD.bazel` picks by the target platform.
`omp` and `uv` have an x86_64 build alone: a test that names one is incompatible with arm64 and must also carry the `x86_64` tag, which sends it to an x86_64 leg.
`//bazel/tools:tool_<name>_test` is the control of each of those tools and of `go`: under the wrapper, its name answers to the declared runfile and prints the pinned release.
`claude`, `codex`, `omp` and `uv` also set `LEGION_TEST_CLAUDE`, `LEGION_TEST_CODEX`, `LEGION_TEST_OMP` and `LEGION_TEST_UV` to that runfile; `nats_servers` sets `TESTNATS_SERVER_2_10_29`, `TESTNATS_SERVER_2_15_1` and `TESTNATS_SERVER_2_15_3`; `quint` sets `QUINT_HOME` to the directory holding its pinned evaluator.
Five tools are not repositories of `bazel/ci_tools.bzl`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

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

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

- `postgresql_server` declares the checksum-pinned PostgreSQL 18 server tree of `//bazel/postgres` (`bazel/postgres/extensions.bzl`: PostgreSQL 18.7 with pgvector and pg_textsearch merged in), for a test that starts its own server, as the launcher's `TestPGDisk` tests do.
  The wrapper puts the tree's `bin/` first on `PATH` and sets `PGBIN` to it, and the tree is in the test's data, so its files are inputs of the test's key.
  It and `postgresql` each set `PGBIN`, so a target names one of them: `tool_attributes` refuses a target that names both.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles and puts the declared tools' directories ahead of the host's on `PATH` before it executes the test.
Tool declaration alone does not install or start a service.
`.bazelrc`'s `ci` config forwards `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` as test inputs, in the versioned canonical encoding described in `.github/ci-notes/ci-caches.md`.
`setup-bazel` writes `LEGION_RUNNER_TOOLS` and empty service identities; the test leg's service step writes a container job's own container (test-browser's image and options), and no job service, into a frozen runtime rc file.
Both ordinary and fresh test invocations read that file's `test:ci --test_env=NAME=value` lines with `--config=ci`.
A target whose `env_inherit` names a service key takes the client's value over the file's, so targets must not inherit those keys.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

The Go macros, shell `harness_test` and `step_test`, and `with_tools_test` accept the per-target `cacheable` opt-out of the `external` that `no-sandbox` or `local` adds.
The full-lane and pull-request browser shards use it; it never lifts the `external` of a target tagged `requires-network` or one that names `job_services`, whose parts take its `job_services` too.
An opt-out requires declared inputs and target-owned services where the test uses services.
The job's server URLs (`bazel/go/services.bzl#JOB_URLS`) reach only an `external` target, which inherits all of them, and a Go service owner, which inherits those of its `job_services` (a `harness_test` service owner, always `block-network`, takes none): `go_test`, `go_test_part`, `harness_test`, `step_test`, `job_steps_test`, `bun_test` and `bun_script_test` add them to its `env_inherit`, and neither `.bazelrc` nor a configuration's flags pass them to a test.
Neither a test's duration nor a comparison of its own results decides whether its result is reused (`.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence`).
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.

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
