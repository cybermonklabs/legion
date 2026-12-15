# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
python3 bazel/bazel_patterns.py inventory                           # CI's configured populations and unchanged executor/cache shapes
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

CI's target membership and invocation flags live in `.github/ci/configurations.json`.
`bazel-shards plan` expands those patterns, preserves each source executor's contiguous share, and writes an immutable `configured-plan.json` with digest-bound label files.
Pull requests apply graph reach and the measured `.github/ci/pull-request-held-back.json` policy.
Merge groups, schedules and ordinary dispatch trains request the full eligible population; a train stays a `workflow_dispatch` event.
To inspect a local committed-head plan with an explicit comparison base:

```sh
work=$(mktemp -d)
bazel run --config=ci //tools/bazelci/cmd/bazel-shards -- plan \
  --configurations .github/ci/configurations.json --workflow .github/workflows/ci.yaml \
  --registry-mode head --base origin/main \
  --out "$work/configured-plan.json"
bazel run --config=ci //tools/bazelci/cmd/bazel-shards -- list \
  --plan "$work/configured-plan.json" --source contracts/contracts
```

`list` prints the plan digest; execution requires that same digest.
A missing, malformed, wrong-head, wrong-run or missing-group manifest is an error, not an empty selection.
Only a complete valid manifest can establish that an entry was not selected.
Native work keeps its existing commands and services; its graph declaration is not proof of a completed execution port.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff` in a merge group and on the daily run, and `lint-fast` runs it on every pull request, both failing on drift; `bazel/test-inventory.sh` runs in `lint / lint-fast` on every pull request and merge group.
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

`go_test` and `harness_test` accept `services = ["postgres"]`, `["postgres_pg_stat"]`, or `["seaweedfs"]`, including combinations.
`bazel/go/services.bzl` maps each name to its server and the environment variables its tests read.
The macros wrap an opted-in target in a `rules_itest` `service_test`.
They wait for its health checks before the test starts and stop its servers when the target ends.

An opted-in `go_test` runs its generated `_inner` and `_run` targets only through that wrapper.
They carry `manual`, so `bazel-shards plan` leaves them out unless a configuration of `.github/ci/configurations.json` names them.
With both `services` and `tools`, `_run` also holds the declared tools, and runs `_inner` through `bazel/tools/with-tools.sh`.
`services` defaults to empty, so existing targets keep their rules, tags, environment and job services.

The wrapper drops the target's `no-sandbox`, `requires-network` and `local` and runs in the sandbox; unless the target also reads a job's server (`job_services`), it is tagged `block-network`, so under linux-sandbox its tests reach only the servers it started, on a loopback of their own.
`.bazelrc` disables network access by default for sandboxed build and test actions; an action that reads a job's server or another network input needs `requires-network`.
This requires a sandbox implementation that isolates the network, such as CI's linux-sandbox; processwrapper-sandbox does not enforce it.
Under gVisor, such as a build-cluster pod, a linux-sandbox action that gets a network namespace of its own fails (`"ioctl": Inappropriate ioctl for device`): gVisor refuses the loopback ioctl that namespace needs.
`.bazelrc` gives every action without `requires-network` such a namespace, so there add `build --sandbox_default_allow_network` to `~/.bazelrc`, which Bazel reads after the workspace's `.bazelrc`.
An action tagged `block-network`, which every target that names `services` is, still gets the namespace with that line, so run those targets on a host whose kernel gives linux-sandbox its namespaces.
Every CI job that builds or tests runs its sandboxed actions under linux-sandbox, a container job's included, and refuses to run without it: `setup-bazel` adds the option lines of `.github/actions/setup-bazel/sandbox.bazelrc` to `~/.bazelrc` once it has a user namespace (`.github/ci-notes/ci-caches.md#the-sandbox`).
`--config=ci` pins no sandbox, so it runs on any machine, the plan and list above included.
`bazel --bazelrc=.github/actions/setup-bazel/sandbox.bazelrc test --config=ci //tools/testservices/sandboxcanary:sandboxcanary_test` runs the canary under CI's sandbox options; it is tagged `manual` so that no wildcard runs it, those options stop Bazel at its start on a machine without unprivileged user namespaces (macOS, a host that restricts them), and without them, since they block the host's sockets inside the sandbox, the canary fails on a host that has those sockets.
A target that names `services` and reads no job's server, with no `no-sandbox`, `requires-network` or `local` of its own, carries no `external`, so its results are reused like any other test's.
One that also reads a job's server names it in `job_services` and receives `requires-network` and `external`; one tagged `no-sandbox`, `requires-network` or `local` also stays `external`.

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
The Go `go_test` and `go_test_part` macros accept `tools = [...]`: a target that names tools but no services is a `with_tools_test` of that name around the go_test `<name>_inner`.
The wrapper is tagged `wraps-go-test`, by which `.github/actions/bazel-test` converts that `sh_test`'s `test.log` into Go test events.
Its `<name>_inner` keeps every other attribute, the run attributes too, and its one tag is `manual`, so no wildcard runs it alone; `.github/scripts/ci-bazel-jobs.test.sh` counts it as held by the unit that holds its wrapper.
The wrapper also sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
A `go_test_part` whose `of` names tools or services reads its base from `<of>_inner` and its public tags from `of`.
Unless it supplies its own tags, a part inherits those tags except `wraps-go-test`, which belongs to the target; service-specific tags and the `cacheable` opt-out are handled as described below.
When `data` is omitted, a part takes the data of its base go_test; explicit `data` replaces it, with the package's `all_files` and `//:bazel_pins` added.
Tool activation is per target; each part runs only the tools it names.
A browser or shell suite can call `with_tools_test` itself.
The tool names are `bun`, `bun_checkout`, `go` and `postgresql`:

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

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  It also declares `//:go_work`, the workspace and module files its go reads; a target that runs it also declares its source inputs.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles and puts the declared tools' directories ahead of the host's on `PATH` before it executes the test.
Tool declaration alone does not install or start a service.
`.bazelrc`'s `ci` config forwards `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` from the client environment as test inputs, in the versioned canonical encoding described in `.github/ci-notes/ci-caches.md`.
In a job that uses the remote cache, `setup-bazel` writes `LEGION_RUNNER_TOOLS`, and for the two service keys the identities of no services.
The two service keys hold a job's own services only where a step runs `runtime-inputs services --bazelrc "$RUNNER_TEMP/runtime.bazelrc"` after the services start and the test step runs `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`; no workflow step does so yet.
That file's lines are `test:ci --test_env=NAME=value`: `--config=ci` on the command line expands `.bazelrc`'s forwarding after every plain `test` line, so a plain line would lose, and the file applies only to a command that passes `--config=ci`.
A target whose `env_inherit` names a service key takes the client's value over the file's, so the API's targets inherit `LEGION_RUNNER_TOOLS` alone.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

The Go macros, shell `harness_test` and `step_test`, and `with_tools_test` accept the per-target `cacheable` opt-out of the `external` that `no-sandbox` or `local` adds.
The full-lane and pull-request browser shards use it; it never lifts the `external` of a target tagged `requires-network` or one that names `job_services`, whose parts take its `job_services` too.
An opt-out requires declared inputs and target-owned services where the test uses services.
The job's server URLs (`bazel/go/services.bzl#JOB_URLS`) reach only an `external` target, which inherits all of them, and a Go service owner, which inherits those of its `job_services` (a `harness_test` service owner, always `block-network`, takes none): `go_test`, `go_test_part`, `harness_test`, `step_test`, `job_steps_test`, `bun_test` and `bun_script_test` add them to its `env_inherit`, and neither `.bazelrc` nor a configuration's flags pass them to a test.
Neither a test's duration nor a comparison of its own results decides whether its result is reused (`.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence`).
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.
