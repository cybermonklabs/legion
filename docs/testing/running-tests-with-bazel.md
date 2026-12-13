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
The `targets` job of `.github/workflows/ci.yaml` runs `.github/scripts/ci-targets/targets.py`, which selects the tests bazel-diff finds the change reaches on a pull request and in a merge group, and every test on a schedule or a dispatch of `main`.
A test's tags give its class: `browser`, then `x86_64`, and arm64 for a test with neither; the job `test-<class>` runs the class's tests, spread over its legs.
A pull request leaves out the tests tagged `slow` (a hold the times table records) or `merge-group-placement`.
What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
The envoy-go legs and the document service's race legs still run natively, in the jobs `envoy-go-legs` and `envoy-go-race-docs`; no run selects a Bazel target tagged `native-envoy-go`, every test of which one of those jobs runs.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
the target `//:gazelle_test` fails on drift, and the `targets` job runs `bazel/test-inventory.sh`.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
With `--git-index`, the copy stages the current disk bytes of declared tracked files and restores tracked symlinks with their original link text; it never adds an undeclared checkout path.
The root source aggregate excludes a linked worktree's `.git` pointer, and `REPO.bazel` excludes generated `__pycache__` directories.
The graph-input checker refuses tracked files under any excluded directory rather than letting their changes reach no target.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

## Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes the test `name`: an `sh_test` that runs `bazel/tools/with-tools.sh`, which resolves the named tools' runfiles and then execs `test`, the wrapped test's executable, with the wrapper's `args`.
The wrapped test is in the wrapper's `data`, so its runfiles are the wrapper's; the wrapper carries the tags, `size`, `timeout`, `env` and `env_inherit` the test runs with, and the tools' data and env (`tool_attributes(names)`).
`exec` keeps the process's environment, standard output and working directory, so the wrapped test writes the `test.log` and the `XML_OUTPUT_FILE` that Bazel reads for the wrapper.
There is no `--run_under` wrapper.
The Go `go_test`, `go_test_part` and `go_tagged_test` macros accept `tools = [...]`.
Tools, a deadline, a database-skip check and a build tag compose into one public test of the original label and one Go test `<name>_inner`.
With tools and a check, the public test runs `deadline.sh` → `with-tools.sh` → `wrapper.sh` → the inner binary, then the check; the deadline bounds tool setup, the binary and the check together.
Without a deadline or tools, their runner is omitted; no intermediate test target is declared.
The inner carries `ci-inner` and `manual`, so no graph selection and no wildcard runs it alone; its public test holds it in `data`.
Run attributes belong to the public test; the inner also keeps the original user's `env`, its arguments, data, build constraints and visibility for source collectors.
The public test sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
A `go_test_part` reads build attributes and the user's `env` from `<of>_inner`, not the parent's generated tool variables; it takes its other run attributes and tags from `of`, except `daily-compare`, which is each target's own.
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
`setup-bazel` passes its actual remote-cache use output to `ci-leg.sh runner-inputs`, which writes the runner and empty-service identities only when that cache started.
The two service keys hold a job's own services only where a step runs `runtime-inputs services --bazelrc "$RUNNER_TEMP/runtime.bazelrc"` after the services start and the test step runs `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`; no workflow step does so yet.
That file's lines are `test:ci --test_env=NAME=value`: `--config=ci` on the command line expands `.bazelrc`'s forwarding after every plain `test` line, so a plain line would lose, and the file applies only to a command that passes `--config=ci`.
A target whose `env_inherit` names a service key takes the client's value over the file's, so the API's targets inherit `LEGION_RUNNER_TOOLS` alone.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.
Local runs without an authenticated remote-cache client forward no runner or service identity; the consumer separately binds its owned result stores to the private host-runner identity probe.

A test tagged `daily-compare` is registered for the scheduled comparison of its cached and fresh results (`bazel run //tools/bazelci/cmd/bazel-cache -- daily`); the registered set of a part of a job is `attr(tags, '\bdaily-compare\b', <part>)`, and no workflow step runs the comparison yet.

The Go macros and shell `harness_test` and `step_test` macros accept the per-target `cacheable` opt-out of automatic `external` tagging.
No target currently uses that opt-out.
A later opt-out requires both target-owned service lifecycle from declared inputs and a matching scheduled comparison for the target's current configuration.
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.
