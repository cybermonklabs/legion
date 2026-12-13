# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.

## Why no step of the job runs in the harness pool

The job's checks are the Go tests of its one Bazel unit, `text-checks/text-checks`, and `.github/actions/bazel-test` runs the reached ones in one `bazel test`.
Bazel runs those targets beside each other, no more at once than the runner has cores, as the harness pool runs the independent checks of lint and envoy-go-build.
So the job's six groups of checks run at the same time with no step that queues a command through the pool.
Each target compiles its own test binary and reads its own files, and none writes what another reads.
The step that points origin/main at the commit this run's tree lands onto stays a plain step before the Bazel run: TestRegistryMoves reads that ref, and the step's fetch is the job's one fetch with a depth.
The jj install and Bun's setup stay plain steps before the Bazel run too: legion-carry's tests run jj checkouts, and its specifier pass runs TypeScript's parser in Bun (tools/moves/internal/tsbridge), so on GitHub Actions those tests fail rather than skip without either, and a test finds both on the runner's PATH, which `.bazelrc` passes to every test (`test --test_env=PATH`).
So does the step that downloads the Go workspace's modules: legion-carry's TestASignalEndsTheCommandThroughItsDeferredCalls builds the command with the host go and GOPROXY=off, from the module cache that step fills, which `.bazelrc` passes to the tests (`test:ci --test_env=GOMODCACHE`).
`//.github/ci/jobs:text-checks_steps` holds the setup-bun action in its data, and the bridge's script, its manifest and its lockfile are embedded sources of `//tools/moves/internal/tsbridge`, which each test that starts a bridge depends on, so a change to either reaches the job.
Bazel keeps each target's log, with its own start and end, in the unit's `bazel-bep-text-checks-text-checks-<leg>` artifact, so the job needs no record of the pool's.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` already supplies their sources and the module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
Keep the compiled `//packages/envoy/infra/core` and `//packages/envoy/infra/gcp` libraries out of the target's `data`: the tests do not read their archives, and those edges make Bazel compile cloud providers.

## Which Go caches the job restores, and for which targets

The job restores two Go families, each in a step of its own, before setup-bazel, whose `export-go-env` runs `go env`, and before the module download, since go makes the module files it writes read-only and tar cannot replace them.

go-daemon, typecheck's family on this job's runner, fills the runner's module cache (`~/go/pkg/mod`) and build cache (`~/.cache/go-build`), which `.bazelrc` passes to the tests (`test:ci --test_env=GOMODCACHE` and `--test_env=GOCACHE`).
Its readers are the unit's host-go targets that declare no `go_modules` tool, and so run go on the job's caches: among them the daemon's `api_census_test` and `supervise_table_pins_test`, Envoy's `textcheck_go_list_test`, the infra module's `textcheck_test`, the move tool's tests that run go, and legion-carry's offline build, whose module cache the download step completes.

go-textcheck-trimpath, which `.github/workflows/ci-caches.yaml`'s textcheck-trimpath job fills, holds what four targets compile under `-trimpath`: the daemon's `textcheck_claims_walk_test` and `textcheck_go_list_test`, Envoy's `api_source_guards_test` and the move tool's `carry_test`.
Those four targets set `LEGION_GO_BUILD_CACHE=job`, so with-tools.sh, which runs each of them as a with_tools_test, keeps the job's GOCACHE and builds with `-trimpath -count=1`, while their module cache is their own, filled from the declared closure (`bazel/tools/with-tools.sh`).
The job restores that family into the same `~/.cache/go-build`, after go-daemon, so every other target keeps the job's build cache as it was.
A second restore of a build cache loses nothing: Go names an action file by its inputs and an output file by its bytes, so a file both entries hold has the same contents.
On an empty build cache of their own the four took 572.0 s, 430.6 s, 396.6 s and 439.4 s, and the job took 14 min 54 s of its 15 minutes (run 49062613982); at the next head the claims walk was still running when the job reached its limit (run 49081546194).
So a run that finds no entry of the family does not reliably fit this job: only a push to `main` fills the family, so pull requests before the first fill on `main` run cold (.github/ci-notes/ci-caches.md#what-the-go-textcheck-trimpath-fill-builds).
