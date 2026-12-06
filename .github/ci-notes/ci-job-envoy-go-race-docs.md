# Notes for the envoy-go-race-docs job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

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

The groups are `.github/go-legs/packages/envoy/internal/dispatch/docs.yaml`, one group per leg, and
the rules they keep are in
[ci-job-daemon-go.md](ci-job-daemon-go.md#why-internaldaemons-tests-run-in-three-legs).

Two things this lane needs that the daemon's did not:

- its step runs the go command under `.github/scripts/race_memory.py`, so the leg's packages and
  `-run` reach it through `xargs env GODEBUG=… RACE_MEM_LIMIT_KB=… …`: `xargs` runs a program and
  not a shell, and `env` is what carries the two variables the step sets.
- the sampler reads the `-json` stream and writes its `Output` fields back out, so a run of this
  lane is not a `-json` stream a rebalance can read as one.
  `.github/scripts/go_legs_groups.py` reads such a run from its verbose lines instead
  (`--- PASS: <test> (<seconds>s)` and `=== PAUSE <test>`), which carry each test's own seconds
  and its pause.

## envoy_go_race_docs: The document service's own race job. Not packages/envoy/**, as envoy_go_race

The document service's own race job. Not packages/envoy/**, as envoy_go_race has:
a race job of twenty minutes or more must not run on every change under that tree
(INFRA-490). This is the closure of ./internal/dispatch/docs/ (`go list -deps -test
-race`), one pattern per directory, with what those packages embed and the testdata
its own tests read - this package's, and pmdoc's, which one of them names through
`..`. A dependency's testdata no test of this job reads is not an input.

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
built, 0 still alive` in job 137289139255), and fails the run as it did there. What the race
build cannot run or runs shrunk runs plain, under the cleanup detector too: the room-memory bounds,
the upload past the decode cap, the settlement that stamps more blocks than ygo's default queue
and the full-size render-reuse storms in envoy-go-race-impossible's step "Test what the race build
cannot run at all or at full size", and the xid window tests, whose gap bound only a plain build
judges, in envoy-go-alone's step "Test the xid window rows, the API's issue-list
bound and the auth service's storm, alone", on a runner nothing else loads.

