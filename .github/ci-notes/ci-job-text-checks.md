# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.

## Why no step of the job runs in the harness pool

The job has two Bazel units: the plain checks in `text-checks/text-checks` and the race-instrumented walks in `text-checks/repository-walks`.
Each `.github/actions/bazel-test` invocation runs only its unit's reached targets.
Bazel runs those targets beside each other, no more at once than the runner has cores, as the harness pool runs the independent checks of lint and envoy-go-build.
The two invocations run in separate steps, with no step queued through the harness pool.
Each target compiles its own test binary and reads its own files, and none writes what another reads.
The step that points origin/main at the commit this run's tree lands onto stays a plain step before the Bazel run: TestRegistryMoves reads that ref, and the step's fetch is the job's one fetch with a depth.
The jj install and Bun's setup stay plain steps before the Bazel run too: legion-carry's tests run jj checkouts, and its specifier pass runs TypeScript's parser in Bun (tools/moves/internal/tsbridge), so on GitHub Actions those tests fail rather than skip without either, and a test finds both on the runner's PATH, which `.bazelrc` passes to every test (`test --test_env=PATH`).
So does the step that downloads the Go workspace's modules: legion-carry's TestASignalEndsTheCommandThroughItsDeferredCalls builds the command with the host go and GOPROXY=off, from the module cache that step fills, which `.bazelrc` passes to the tests (`test:ci --test_env=GOMODCACHE`).
`//.github/ci/jobs:text-checks_steps` holds the setup-bun action in its data, and the bridge's script, its manifest and its lockfile are embedded sources of `//tools/moves/internal/tsbridge`, which each test that starts a bridge depends on, so a change to either reaches the job.
Bazel keeps each target's log, with its own start and end, in its unit's `bazel-bep-text-checks-<unit>-<leg>` artifact, so the job needs no record of the pool's.

## Why the repository walks use a separate race unit

`api_repository_walk_test` reads the whole repository through `//:tree`.
Its projection guard parses sources concurrently, so the target runs once under `--config=race` in `text-checks/repository-walks`.
Keeping it out of the Postgres-backed `envoy-go-race-api/legs` unit prevents unrelated repository changes from selecting that product suite.
The existing database-free `text-checks` runner executes both units, and each is a configured population of its own: `text-checks` with plain flags and `text-checks-repository-walks` with `--config=race` (`.github/ci/configurations.json`).
An executed test's instrumentation comes from its own unit and target's canonical BEP configuration with its test log, not the outer job's name.
The job admits either selected unit, and each Bazel step tests its own unit's selection.
When `changes` fails, the fail-open term admits both steps, and `.github/actions/bazel-test` runs each unit's configured plan, or fails when `changes` wrote no plan.
The workflow expression harness's `test_fail_open_text_checks_sub_job` (`.github/scripts/workflow-expressions.test.sh`) tests job admission with only the job-level fail-open clause removed.
It leaves the step clauses intact, so the negative control isolates job admission.
Separate configured populations keep non-Go and plain targets out of the race-configured invocation.
The job and test timeouts remain unchanged.

## Why the repository-walk binary compiles source readers alone

`api_repository_walk_test` declares the two source-walk tests and their shared scan support as its compilation inputs.
It does not embed the API application or compile the unrelated API test files: neither source walk calls them.
The projected-table list and clause reader are shared with the API's database tests, and the cursor-fill check with the item-writer census.
The target runs in `text-checks/repository-walks` with race instrumentation, `//:tree` data, external runner tags and the API test timeout.
Its explicit `-test.parallel=8` matches `apiTestParallelism` without starting the API's database harness.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` already supplies their sources and the module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
Keep the compiled `//packages/envoy/infra/core` and `//packages/envoy/infra/gcp` libraries out of the target's `data`: the tests do not read their archives, and those edges make Bazel compile cloud providers.
