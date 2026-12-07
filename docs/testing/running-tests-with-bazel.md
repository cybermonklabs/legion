# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/affected.sh origin/main HEAD                                 # test targets bazel-diff reaches from base to head (hashes both commits, stores nothing between runs)
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff` and `bazel/test-inventory.sh` on every non-draft run and fails on drift.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).

## Putting a CI check into the build graph

`ci.yaml` has no path filter.
Its `changes` job selects a job when `bazel/affected.sh` (bazel-diff) reaches a test target of one of the job's units, and it reaches each test target that holds a changed file in its `srcs`, `data` or `deps`, directly or through another target.
To make a change to a file run a check, make the file an input of the check's test target, and put that target in a unit of the job.
`.github/ci-notes/ci.md`, "How the changes job selects jobs and targets with Bazel", says how the selection works; each point below says where one kind of check goes.

1. **A Go test or package:** run `bazel run //:gazelle`, which writes each package's `go_test` target, `<dir>_test`.
   The `go_test` macro (`bazel/go/defs.bzl`) adds the package's own files (`:all_files`) and `//:bazel_pins` to the test's `data`, and Gazelle writes `glob(["testdata/**"])`, so a test names in its `data` only each file outside its package that it reads at run time (a fixture of another package, a migration, a tree walk), with `# keep` after the label.

2. **A Bun test (`*.test.ts`, `*.test.tsx`):** a `bun_test` (`bazel/bun/defs.bzl`) in the package's `BUILD.bazel`, named `bun_test` (`bun_test_<lane>` for a second run the job reports on its own).
   Its `srcs` are the test files, and its `data` names every other file the tests read.
   A package script, such as a typecheck, a lint or a build, is a `bun_script_test` named after its script.

3. **A shell harness (`*.test.sh`) or a Python test (`*_test.py`, `test_*.py`):** a `harness_test` (`bazel/sh/defs.bzl`) in the `BUILD.bazel` of the harness's own directory, named after the file without its `.sh`, with each `-` and `.` as `_` (`check-workflow-files.test.sh` is `check_workflow_files_test`).
   Its `data` names every file the harness reads.
   A Python unittest takes the src `//bazel/sh:python-unittest.sh`, its `args` are its directory from the root and its modules, and its `data` holds the modules, as `//scripts/search-measure:unittest_test` does.

4. **A step that cannot run in the sandbox** (a browser leg, the docs build, an image build): a `step_test` (`bazel/sh/defs.bzl`) with its `command` as a list of words, its `directory` from the root and `tags = ["no-sandbox"]`, without which the macro fails.
   Its `data` names every file the command reads.
   The model is `e2e_embedder` in `packages/dispatch/BUILD.bazel`.

5. **A gate in a workflow step** (a script, a local action, a file those read): add it to the `data` of `//.github/ci/jobs:<job>_steps` (`job_steps_test`) in `.github/ci/jobs/BUILD.bazel`, where `<job>` is the job's id in `ci.yaml`.
   A change to any of those files runs that job whole.
   A test file a step runs (a harness, a Bun test) belongs to its own test target, not to this list.

6. **The job runs its targets:** the target's label, or a pattern that matches it, is in the `BAZEL_TARGETS` of one of the job's units.
   A unit is two lines in the `env:` of the sub-job that runs it: `BAZEL_UNIT: <ci.yaml job id>/<unit>[<legs>]` (one leg without the brackets) and `BAZEL_TARGETS: <patterns>`, separated by whitespace, where a leading `-` subtracts.
   `bazel/bazel-select.sh` reads the units from these lines of the workflows at the head.
   The sub-job sets Bazel up with `./.github/actions/setup-bazel` and runs its unit with `./.github/actions/bazel-test`, whose `with:` gives `job: <ci.yaml job id>`, `unit: <unit>` and `changes:` (`toJSON(needs.changes)`, which a called workflow takes as its input `ci-ok-changes`).
   When a sub-job's caller can run without the sub-job's unit, the sub-job's `if:` tests that the unit is in `bazel_units`.
   The model is the `embedder` job of `.github/workflows/dispatch-browser.yaml`.

7. **Before the push**, each of these exits 0:

   - `bazel run //:gazelle -- -mode=diff`, the `lint` job's Gazelle check;

   - `.github/scripts/ci-bazel-jobs.test.sh`, whose cases run `bazel/test-inventory.sh` and `bazel/tree-aggregates.sh --check` among others (`bazel/tree-aggregates.sh` with no argument writes a new package into the aggregates that lack it);

   - `bazel/bazel-select.test.sh`, when the change touches `bazel/bazel-select.sh` or `.github/actions/bazel-test`;

   - `.github/scripts/ci_citations.py`, which `lint` runs on every change;

   - `.github/scripts/check-workflow-files.sh` and actionlint (`//.github/scripts:actionlint`, which the `ci-filters` job runs), when the change touches `.github/`.
