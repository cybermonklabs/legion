# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Why no step of the job runs in the harness pool

The job's one Bazel unit, `text-checks/text-checks`, runs its Go targets and `//packages/dispatch:query_census_test`, and `.github/actions/bazel-test` runs the reached targets in one `bazel test`.
Bazel runs those targets beside each other, no more at once than the runner has cores, as the harness pool runs the independent checks of lint and envoy-go-build.
The checks run at the same time with no step that queues a command through the pool.
Each target reads its own declared files, and none writes what another reads.
The step that points origin/main at the commit this run's tree lands onto stays a plain step before the Bazel run: TestRegistryMoves reads that ref, and the step's fetch is the job's one fetch with a depth.
The jj install and Bun's setup stay plain steps before the Bazel run too: legion-carry's tests run jj checkouts, and its specifier pass runs TypeScript's parser in Bun (tools/moves/internal/tsbridge), so on GitHub Actions those tests fail rather than skip without either, and a test finds both on the runner's PATH, which `.bazelrc` passes to every test (`test --test_env=PATH`).
The query census fixture harness also uses Bun to read the fixtures' split OpenAPI documents through the real assembler, with no package install.
The step that downloads the Go workspace's modules also stays before the Bazel run: legion-carry's TestASignalEndsTheCommandThroughItsDeferredCalls builds the command with the host go and GOPROXY=off, from the module cache that step fills, which `.bazelrc` passes to the tests (`test:ci --test_env=GOMODCACHE`).
`//.github/ci/jobs:text-checks_steps` holds the setup-bun action in its data, and the bridge's script, its manifest and its lockfile are embedded sources of `//tools/moves/internal/tsbridge`, which each test that starts a bridge depends on, so a change to either reaches the job.
Bazel keeps each target's log, with its own start and end, in the unit's `bazel-bep-text-checks-text-checks-<leg>` artifact, so the job needs no record of the pool's.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` already supplies their sources and the module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
Keep the compiled `//packages/envoy/infra/core` and `//packages/envoy/infra/gcp` libraries out of the target's `data`: the tests do not read their archives, and those edges make Bazel compile cloud providers.
