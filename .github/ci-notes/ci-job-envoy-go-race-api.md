# Notes for the Dispatch API's test groups

The derivation of how internal/dispatch/api's tests split into groups, measured while the
envoy-go-race-api job ran them in legs of its own. Its targets run in the shard jobs now, in the
configuration of `.github/ci/configurations.json` whose pattern set comes from
envoy-go-race-api. A value's own arithmetic stays beside the value.

[Source context for “The race lane: what it runs, why it is three jobs, and what is not in it” copied from ci.md](ci.md#the-race-lane-what-it-runs-why-it-is-three-jobs-and-what-is-not-in-it)

## Why the API's tests run in three legs

`internal/dispatch/api` is one package, and it set this lane's time: 1,476.4 s of a 1,578.6 s step.
Measured on this lane's own runner, in the throwaway run
[45669988563](https://github.com/cybermonklabs/legion/actions/runs/45669988563) (branch
ci/envoy-race-split-measure, deleted after it) on `ubuntu-24.04-arm` with this job's Postgres
service and its command, `-json` for each test's own time and `/proc/stat` every 5 s (job
139402324284):

- **The step is not CPU-bound**, so a bigger runner would buy little: the four vCPUs were 47.1%
  busy over the step. It is not evenly busy either — the 5-second intervals read a median of
  34.6% and a 90th percentile of 97.6%, with 125 of 315 above 90% — because the package's 2,788
  tests run 8 at a time (`apiTestParallelism`) in bursts between waits on the service.
- **The tests' own times sum to 5,835 s**, a mean 3.95 running over the package's 1,476 s, and
  the 174 tests that run alone sum 847 s. So the lever is more test slots, which means more
  runners: a leg of its own for each group of its tests.
- **One test was 595 s of that**, `TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter`,
  and it ran alone, so it blocked every other test of its own leg: the first three groups gave it
  a leg of its own, and in run 45717135535 that leg took 609.9 s beside 412.2 and 417.0 s.

#5634 then ran that test's rows on eight worlds at once, and it fell to 95 s. The groups were
dealt again from two runs of the whole package on this lane's runner at main 3ebc542c, which
carries #5634 (throwaway run
[45782644966](https://github.com/cybermonklabs/legion/actions/runs/45782644966), branch
ci/envoy-api-redeal-measure, deleted after it; jobs 139781577470 and 139781577002, `go test -json
-count=1 -race -timeout 70m`): the package took 1,043.1 and 999.0 s, its 2,900 tests summing
4,893 and 4,753 s, the 221 that run alone 473 and 457 s. Each test weighs the longer of its two
times, or that over 8 where it runs beside others, and the three groups model 357 s each. A test
that runs alone is still the floor of its leg, and the longest is now that one at 95 s, so three
legs are far from it.

The groups are `packages/envoy/internal/dispatch/api/test_groups.bzl`, one `go_test_part` target
per earlier group and the package's own `api_test` skipping them so it runs the last group and any
test added later, under the rules in
[ci-job-daemon-go.md](ci-job-daemon-go.md#why-internaldaemons-tests-run-in-three-legs): each test
in one target, held by `.github/scripts/go_name_lists.py` (rules 1 and 4), and an anchored
`-test.run` on each part.

Every `packages/envoy` package lands in a configuration: the pattern set from envoy-go/legs,
`//packages/envoy/...`, takes each package no other pattern set runs (it subtracts the packages of
the others, such as those from envoy-go-race, envoy-go-race-api, envoy-go-race-docs,
envoy-go-claim-model, envoy-go-checks, text-checks and envoy-go-build), and the one from
envoy-infra-build `//packages/envoy/infra/...`, the infra module's, so a package added later is
picked up without a hand edit; `bazel/test-inventory.sh` holds every test file to a test target,
and `.github/scripts/ci-bazel-jobs.test.sh` every configuration's patterns to the Bazel graph.

## The race lane: what it runs, why it is three jobs, and what is not in it

api then sat apart, on a runner of its own, because isolation is what made it fast: sharing a
runner, the race binaries contended for the four vCPUs, and alone api fell from 1099.487 s to
746.718 s.

envoy-go-race-api's tests drive the Dispatch store, so its job carries the lane's Postgres
service.
