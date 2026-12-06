# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Why no step of the job runs in the harness pool

The job's checks are the Go tests of its one Bazel unit, `text-checks/text-checks`, and `.github/actions/bazel-test` runs the reached ones in one `bazel test`.
Bazel runs those targets beside each other, no more at once than the runner has cores, as the harness pool runs the independent checks of lint and envoy-go-build.
So the job's six groups of checks, which were six `go test` calls before they were Bazel targets, run at the same time with no step that queues a command through the pool.
Each target compiles its own test binary and reads its own files, and none writes what another reads.
The step that points origin/main at the commit this run's tree lands onto stays a plain step before the Bazel run: TestRegistryMoves reads that ref, and the step's fetch is the job's one fetch with a depth.
Bazel keeps each target's log, with its own start and end, in the unit's `bazel-bep-text-checks-text-checks-<leg>` artifact, so the job needs no record of the pool's.
