# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.

## Why no step of the job runs in the harness pool

The text-checks job's checks are the Go tests of its one Bazel unit, `text-checks/text-checks`, and `.github/actions/bazel-test` runs the reached ones in one `bazel test`.
Bazel runs those targets beside each other, no more at once than the runner has cores, as the harness pool runs the independent checks of lint and envoy-go-build.
So the job's six groups of checks run at the same time with no step that queues a command through the pool.
Each target compiles its own test binary and reads its own files, and none writes what another reads.
The step that fetches the commit this run's tree lands onto stays a plain step before the Bazel run: TestRegistryMoves reads that commit, which the step names in REGISTRY_BASE_SHA, and the step's fetch is the job's one fetch with a depth.
The jj install and Bun's setup stay plain steps before the Bazel run too: legion-carry's tests run jj checkouts, and its specifier pass runs TypeScript's parser in Bun (tools/moves/internal/tsbridge), so on GitHub Actions those tests fail rather than skip without either, and a test finds both on the runner's PATH, which `.bazelrc` passes to every test (`test --test_env=PATH`).
So does the step that downloads the Go workspace's modules: legion-carry's TestASignalEndsTheCommandThroughItsDeferredCalls builds the command with the host go and GOPROXY=off, from the module cache that step fills, which `.bazelrc` passes to the tests (`test:ci --test_env=GOMODCACHE`).
`//.github/ci/jobs:text-checks_steps` holds the setup-bun action in its data, and the bridge's script, its manifest and its lockfile are embedded sources of `//tools/moves/internal/tsbridge`, which each test that starts a bridge depends on, so a change to either reaches the job.
Bazel keeps each target's log, with its own start and end, in the unit's `bazel-bep-text-checks-text-checks-<leg>` artifact, so the job needs no record of the pool's.
The text-checks-daemon-textcheck job runs one target, the unit `text-checks/daemon-textcheck`, and none of the steps above.

## Why the daemon's textcheck_test runs in a job of its own

`//packages/daemon/internal/textcheck:textcheck_test` is the target of this file that failed merge groups on defects of their members' own, and it is fast.
In the merge-train groups of 2026-12-12 to 2026-12-14 it failed on the defects of three members (#9241, #9335 and #9387) whose own pull-request runs never ran it, among them a test file written without the fork lock that `TestEveryProgramFileIsWrittenUnderTheForkLock` requires (#9387, group 74, run 49288858190).
Over the same runs it took 50 s at the median and 108 s at the 90th percentile, and 46% of pull requests reach it.
The `text-checks` job as a whole took 11.2 min at the median and 12.6 min at the 90th percentile over 63 merge-group runs, above the ten minutes a pull-request job may take at its 90th percentile.
So `text-checks-daemon-textcheck` runs that one target on every pull request that reaches it, in the merge group, on the daily run and on a manual run, and `text-checks` runs the other targets and is held on a pull request (`.github/ci/pull-request-held-back.json`).
A merge group still runs each target once.

The target runs the host go: its claims walk tests plant small modules and load each with go/packages.
The planted modules import only the standard library and modules replaced by a local directory, so go downloads nothing.
Go comes from setup-go, which reads `packages/envoy/go.mod`, whose Go version is the daemon module's too, and the test finds it on the PATH `.bazelrc` passes to every test (`test --test_env=PATH`).
The job exports no Go environment to its tests (setup-bazel's `export-go-env` stays off), so go builds into a cache under the test's own HOME, which `.bazelrc` sets to `$TEST_TMPDIR`, and the job restores no go-daemon.
That holds under both of Bazel's sandboxes: CI's runners run tests in `processwrapper-sandbox` (the strategy the job's BEP records), and `linux-sandbox` mounts a cache outside the test read-only, where go fails to open it.
The walks, not the build, take the test's time: on 4 cores it took 86 s with an empty Go build cache and 121 s with a warm one.
The unit's configuration passes no `--test_timeout`, so Bazel's 300 s limit for a test of medium size applies, which this one is; the test took 17.7 s and 24.2 s in the job's first runs and 161 s from nothing on 4 cores.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` already supplies their sources and the module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
Keep the compiled `//packages/envoy/infra/core` and `//packages/envoy/infra/gcp` libraries out of the target's `data`: the tests do not read their archives, and those edges make Bazel compile cloud providers.
