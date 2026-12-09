# Notes for the document service's test groups

The derivation of how internal/dispatch/docs's tests split into groups, measured while the
envoy-go-race-docs job ran them in legs of its own. Its targets run in the shard jobs now, in the
configuration arm64-race-docs of `.github/ci/configurations.json`, whose pattern set comes from
envoy-go-race-docs/legs. A value's own arithmetic stays beside the value.

## Why the document service's tests run in three legs

`internal/dispatch/docs` is one package, and it is this lane's whole step: 1,430.0 s in the
throwaway run [45669988563](https://github.com/cybermonklabs/legion/actions/runs/45669988563)
(branch ci/envoy-race-split-measure, deleted after it), job 139402324250, on `ubuntu-24.04-arm`
with this job's Postgres service, its memory sampler, its cleanup detector and its command, with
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

The groups are `packages/envoy/internal/dispatch/docs/test_groups.bzl#GROUPS`: each group but
the last is a `go_test_part` target (`docs_group1_test`, `docs_group2_test`) that runs its names,
and the package's own `docs_test` skips them and runs the last group. The rules the groups keep
are in [ci-job-daemon-go.md](ci-job-daemon-go.md#why-internaldaemons-tests-run-in-three-legs).

This configuration needs one thing the daemon's does not: Bazel runs each test binary under
`.github/scripts/race_memory.py` (its `run_under`), with `RACE_MEM_LIMIT_KB` passed by
`--test_env`. The sampler reads the binary's `-test.v=test2json` lines to name the tests running
at each sample, and passes every line to the target's `test.log` unchanged.
