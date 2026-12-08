# Notes for the document service's test groups

The derivation of how internal/dispatch/docs's tests split into groups, measured while the
envoy-go-race-docs job ran them in legs of its own. Its targets run in the shard jobs now, in the
configuration of `.github/ci/configurations.json` whose pattern set comes from
envoy-go-race-docs. A value's own arithmetic stays beside the value.

[Source context for “Why the document service runs alone under the race detector” copied from ci.md](ci.md#why-the-document-service-runs-alone-under-the-race-detector)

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

## Why the document service runs alone under the race detector

The document service alone, under the race detector, with a deadline of its own. It is by far
the slowest package of the race lane - 1773 s of the 1842 s the first step of envoy-go-race
spent on main at 14d907b6 (job 123461966609) - and sharing a 30-minute step with the other
five groups left it no headroom: that step died on go test's own deadline at job 123503246603.
Its own filter is the closure of this one package, not packages/envoy/**, so a change
elsewhere in the module does not start this job. No Bun: no test file here runs it, and no
job of this lane installs it. It runs under -race because a read that walks a live document
without its lock races the room's peers, which no ordinary run shows
(`packages/envoy/internal/dispatch/docs/live_read_race_test.go#TestReadsOfALiveDocumentRunBesideItsPeers`,
LEGION-499).

The same run is the package's run under Go's cleanup detector: GODEBUG=checkfinalizers=1 makes
the runtime report a cleanup or a finalizer whose closure or argument reaches the object it is
attached to, a cycle that keeps that object alive for the life of the process, and that is the
defect that held this package's memory (dispatch://INFRA-1085). This is the only package of the
repository that registers a cleanup, so no other job needs it. The detector is the runtime's own
bookkeeping and runs beside the race detector in one process, so no job runs the package again
for it: the job envoy-go-docs-finalizers that ran all of its tests a second time, plain, for this
detector alone (994.286 s, job 137289139624, against 1770.949 s for this run, job 137289139255)
is gone.
The package's TestMain count of the services its tests left alive, which that job ran with -v
to print, prints here too, since -json streams the binary's own output (`docs: 1286 services
built, 0 still alive` in job 137289139255), and fails the run as it did there.
