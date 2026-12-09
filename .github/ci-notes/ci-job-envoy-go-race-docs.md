# Notes for the envoy-go-race-docs job's steps

The derivations and the history of `.github/workflows/ci-job-envoy-go-race-docs.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its job or step rests on. A value's own arithmetic stays beside the value.

## Why the document service's tests run in three legs

The following timings are historical native `go test -race` measurements, not Bazel measurements.
`internal/dispatch/docs` was one package and this lane's whole step: 1,430.0 s in the
throwaway run [45669988563](https://github.com/cybermonklabs/legion/actions/runs/45669988563)
(branch ci/envoy-race-split-measure, deleted after it), job 139402324250, on `ubuntu-24.04-arm`
with this job's Postgres service, its memory sampler, its cleanup detector and its native command, with
`/proc/stat` every 5 s:

- **The step is not CPU-bound**: the four vCPUs were 52.8% busy, the 5-second intervals a median
  of 50.9% and a 90th percentile of 91.1%, 35 of 285 above 90%. `MemAvailable` never fell below
  8.97 GiB, and the sampler's own peak reading was 5,264,676 kB of the 8,388,608 kB limit.
- **The 1,121 tests' own times sum to 3,831 s** over that 1,430 s, so about 2.7 running at once:
  more slots means more runners.
- **The two longest tests are 491.6 s and 321.8 s**
  (`TestAMarginWriteMatchesTheWholeDocumentWrite` and
  `TestACaptureNeverReusesARenderingTheForkHasMovedPast`), so no split takes this lane below about
  500 s until those two are shorter.

Three legs, from the measured times: each models 444 s, and the longest test's 491.6 s is the
floor of the leg that holds it. A fourth leg would move nothing.

The legs run the package's test groups, as `packages/envoy/internal/dispatch/docs/test_groups.bzl` lists them.
Each group but the last is a `go_test_part` with an anchored `-test.run` of its names (`docs_group1_test` and `docs_group2_test`), and the package's own `docs_test` skips them and runs the last group.
So a test added later lands in `docs_test` with no edit.
The `changes` job deals the unit's reached targets out to its three legs (`envoy-go-race-docs/legs[3]`), and each leg runs its share under `--config=race` through `.github/actions/bazel-test`.
`.github/scripts/race_memory.py` runs each test binary (`--run_under`) and records the tests running at each memory sample, and `RACE_MEM_LIMIT_KB=8388608` gives it its 8 GiB bound.
`GODEBUG=checkfinalizers=1`, in the docs targets' own `env`, enables the cleanup detector.
The Go test events are uploaded even on failure.
The caller retains the existing draft, event and lane-label rules, and its output reads the selector's reach of the unit.
When `changes` did not succeed, the legs job restores all three shares and `bazel-test` runs the unit whole.
With successful `changes`, an absent unit skips the job and a selected unit keeps its reached-target matrix.

## How the native test groups are validated

No job of `ci.yaml` runs the native groups of `.github/go-legs/packages/envoy/internal/dispatch/docs.yaml` now: the Bazel groups above replaced them.
When `.github/scripts/go_legs.py` runs, it validates the module's [package assignments](ci-job-envoy-go.md#how-the-native-package-assignments-are-validated) before selecting a document-service group.
The group file must name exactly the job's legs in `.github/go-legs.yaml`.
Each group runs the package alone, with an anchored `-run=^(<name>|...)$` pattern that includes each selected top-level test's subtests.
The helper lists the current package's tests with `go test -list . -race`, using the run's own build flags, and includes tests, fuzz tests and examples, but not benchmarks.

A test no group names is a warning, not an error.
Every leg uses the name's CRC32 modulo the group count as an index into the sorted group keys.
That group's leg runs it, so a newly added test still runs once without an assignment edit.
A listed name the package no longer declares is also a warning and is left out of the pattern.
Remove or rename that entry in the same change as the test.
Use `.github/scripts/go_legs_groups.py` with measurements from a run on the legs' runner to rebalance the native groups.

Duplicate membership, a group with no current test after automatic assignment, a pattern above the helper's 100,000-character limit, or a mismatch between the manifest's groups and the group file is an error.
The helper prints no test arguments on an error.
A caller's `pipefail` and `xargs -r` then fail the leg without running a partial group or passing an empty test run.
