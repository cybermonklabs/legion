# Notes for the envoy-go-race-docs job's steps

The derivations and the history of `.github/workflows/ci-job-envoy-go-race-docs.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its job or step rests on. A value's own arithmetic stays beside the value.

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

The native groups are `.github/go-legs/packages/envoy/internal/dispatch/docs.yaml`.
Each of the three static legs asks `.github/scripts/go_legs.py` for its anchored `-run` pattern.
The helper lists the current package's tests with `go test -list . -race`, rejects duplicate membership,
and assigns a test no group names to one group with a warning, so later additions still run.
Prepared `test_groups.bzl` and Bazel targets remain available, but do not select or execute this job.

Each leg pipes that pattern and package through `xargs -r` to `.github/scripts/race_memory.py go test -json -race -count=1 -timeout 60m`.
`set -o pipefail` preserves a failed listing, `GODEBUG=checkfinalizers=1` enables the cleanup detector,
and `RACE_MEM_LIMIT_KB=8388608` gives the sampler its 8 GiB bound.
The native JSON events are uploaded even on failure.
The caller retains the existing draft, event and lane-label rules without a graph-reach prerequisite.
