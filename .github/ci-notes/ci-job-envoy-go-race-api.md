# Notes for the envoy-go-race-api job's steps

The derivations and the history of `.github/workflows/ci-job-envoy-go-race-api.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its job or step rests on. A value's own arithmetic stays beside the value.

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
times, or that over 8 where it runs beside others, and the three groups modeled 357 s each. The
longest test that ran alone was then that one at 95 s.

The current cut uses the top-level tests' elapsed times from the three `test.log` artifacts of
[47948815737](https://github.com/cybermonklabs/legion/actions/runs/47948815737) at `e1d913cc`
(jobs 147086430368, 147086430455 and 147086430411, legs 1–3). That run timed all 4,074 tests the
race legs run: 929, 915 and 2,230 before the cut. The targets took 267.4, 327.6 and 1,988.2 s.
Of the package's 4,129 top-level tests, another 48 need a non-race build, three need `basebuild`,
and four are the repository walks and module-wide source guards the BUILD file skips here.

The cut keeps the earlier serial/parallel weighting, with eight slots (`apiTestParallelism`),
but accounts for parallel subtests and the long-test tail. A parallel test's slot demand is its
own elapsed time plus its paused descendants' elapsed times; a parent's reported elapsed alone
leaves out its parallel subtests. Each leg models `S + P / 8 + 7 * L / 8`, where `S` is its
serial tests' elapsed sum, `P` its parallel tests' slot-demand sum, and `L` the largest such
demand. The tail term keeps a long test from being modeled as though eight slots could divide it.
This is a conservative scheduling estimate at the recorded load, not a measured new leg time;
setup, compilation and a change in contention are outside it.

| Race leg | Tests after the cut | Modeled seconds before | Modeled seconds after |
| --- | ---: | ---: | ---: |
| 1 (`api_group1_test`) | 148 | 437.8 | 1,458.3 |
| 2 (`api_group2_test`) | 1,093 | 406.5 | 1,458.2 |
| 3 (`api_test`, the remainder) | 2,833 | 2,590.5 | 1,414.3 |

The cut minimizes the number of names in the first two groups while keeping each estimate
within 10% of its scenario's mean and the last leg at least 3% lighter than either other leg.
Those groups hold 1,241 names, down from 1,844: heavy tests take explicit names, while the many
light tests stay in the remainder. That keeps the one `-test.skip` argument small.
The two `-test.run` arguments and the skip argument each stay below 98,304 bytes, three quarters
of Linux's 131,072-byte single-argument limit. Their sizes include the terminating NUL:

| Argument | Bytes at `e1d913cc` | Bytes after the cut |
| --- | ---: | ---: |
| Group 1 `-test.run` | 47,646 | 7,803 |
| Group 2 `-test.run` | 47,181 | 57,782 |
| `api_test` `-test.skip` | 94,999 | 65,757 |

The five long tests spread across the legs: `TestSearchAnswersMainsRowsOrderTotalAndReachable`
in leg 1; `TestAPriorityListAnswersAsTheMergeBaseAnswers` and
`TestRepeatedInsertsCannotGrowADocumentPastWhatOneUploadMayHold` in leg 2; and the two
`TestAPriorityListAnswersAsTheMergeBaseAnswersBefore*` tests in leg 3.
`TestASearchAtACutKeepsMainsWindowsAndAnswers` stays away from the long search test, in leg 3:
its own elapsed is 0.01 s, but its parallel subtests bring its slot demand to 1,028.18 s.
The PostgreSQL restore test stays in group 2, whose target gets the PostgreSQL 18 client.

The partition also balances the separately recorded, heavier load of
[47949092700](https://github.com/cybermonklabs/legion/actions/runs/47949092700), attempt 1
(jobs 147085062989, 147085062984 and 147085062927): the same model changes from 280.6, 312.4 and
4,825.0 s to 2,426.0, 2,716.5 and 2,266.6 s. That run did not finish the search-at-a-cut oracle;
these sensitivity estimates use its completed PR-run measurement, not an upper bound for that
unfinished test. PR-run readings remain the primary estimates. The last leg is lighter in both
scenarios to leave room for a test added later, and untimed tests keep their original leg.

The groups are `packages/envoy/internal/dispatch/api/test_groups.bzl`, one `go_test_part` target
per earlier group and the package's own `api_test` skipping them so it runs the last group and any
test added later, under the rules in
[ci-job-daemon-go.md](ci-job-daemon-go.md#why-internaldaemons-tests-run-in-three-legs): each test
in one target, held by `.github/scripts/go_name_lists.py` (rules 1 and 4); an anchored `-test.run`
on each part; `bazel/bazel-select.sh` spreading the reached targets across the unit's three legs;
and ci-ok reads the legs through ci.yaml's caller
([ci.md](ci.md#a-job-split-into-legs-is-judged-through-its-caller)).

What is new here, beside the daemon's: each leg runs under `.github/actions/bazel-test` with
`-test.v=test2json`, and the job `envoy-go-race-api-database-skips`, once every leg passed, feeds
each api target's `test.log` from the legs to `packages/envoy/scripts/database-skips.sh --report`
with that target's own `-test.run` or `-test.skip`, which it reads with `bazel query`. The
package's `EXPECTED_SKIPS` lines name tests of all three targets, and `--report` holds each line
whose test the target's pattern takes to a test the report holds, so the job holds the lines of
every target that ran and none of a target the change did not reach, and a deleted or renamed
test's line still reads `UNKNOWN` in the report of the target that would take it.

Every `packages/envoy` package lands in a Bazel unit: `envoy-go`'s `//packages/envoy/...` takes
each package no other unit runs (it subtracts the packages of the others, such as `envoy-go-race`,
`envoy-go-race-api`, `envoy-go-race-docs`, `envoy-go-claim-model`, `envoy-go-checks`,
`text-checks` and `envoy-go-build`), and `envoy-infra-build`'s `//packages/envoy/infra/...` the
infra module's, so a package added later is picked up without a hand edit;
`bazel/test-inventory.sh` holds every test file to a test target, and
`.github/scripts/ci-bazel-jobs.test.sh` every test target to a unit.
