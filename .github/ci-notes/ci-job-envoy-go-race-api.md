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
times, or that over 8 where it runs beside others, and the three groups model 357 s each. A test
that runs alone is still the floor of its leg, and the longest is now that one at 95 s, so three
legs are far from it.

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

## Why the check-states tests run in a job of their own

A Verification check's `ci_check` names the check run that proves it at every pull-request head.
The legs are not stable names for that proof: `bazel/bazel-select.sh` spreads each unit's reached
targets across its legs, so the leg running a test depends on the other targets a change reaches.

`envoy-go-race-api-check-states`, named `envoy-go-race-api (check states)`, runs one unit on one
runner: `envoy-go-race-api/check-states`, under `--config=race`, with the legs' Postgres, database
URLs, Go and Bun setup, service-settings read-back, connection-ceiling check and race flags.
Its sole target, `//packages/envoy/internal/dispatch/api:api_check_states_test`, is a `go_test_part`
of `api_test` with an anchored `-test.run` of the eleven tests the Verification checks name:

- `TestAStateEventIsPublishedForEachCheckAtEachOpenHead`;
- `TestAFormerHeadOfAnOpenPullRequestKeepsItsStates`;
- `TestAChangeOfStatePublishesOneCheckStateChangedEvent`;
- `TestAMarkThatNoStartSettledIsSettledByTheBackgroundPass`;
- `TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason`;
- `TestATestHandoffComesAfterTheStatesItsResultsCaused`;
- `TestTheSerialCountsEachStateEventOfTheIssue`;
- `TestASettledCIRunPublishesTheStateOfItsCheck`;
- `TestEachKindOfChangePublishesTheNewState`;
- `TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes`;
- `TestOneEventForEachChangeOfAStateAndNoneWhenAResultChangesNoState`.

The eleven tests run in the last group, `api_test`, without entries in `test_groups.bzl`.
They run in the legs as well as under the stable name above.
The legs name only `api_group1_test`, `api_group2_test` and `api_test`.
`envoy-go/legs` subtracts the API package whole.
Every other API unit names its targets individually.
Only `envoy-go-race-api/check-states` reaches `api_check_states_test`.

The graph and existing lane terms still select the outer `envoy-go-race-api` caller in `.github/workflows/ci.yaml`.
Whenever that caller runs, this fixed-name job runs without another test of its unit's presence in `bazel_units`.
`bazel_units` lists only units with a reached target, so such a test would skip the job, and its check run would conclude `skipped`, on any run that selects the caller without reaching this unit.
A later component can inherit a check's `ci_check` while its own diff reaches none of this unit's proof targets.
The named check run must still prove that check at the current head: a skipped job or an earlier head's pass supplies no current-head proof.
The legs keep their own test of the `legs` unit's presence and run only their reached targets.
Its race step uses `whole-unit: 'true'` on `.github/actions/bazel-test` to run every target `envoy-go-race-api/check-states` declares under `--config=race`, regardless of the reached subset.
The job cannot pass with a declared proof target left out.
The action reads the unit's declared patterns through `bazel/bazel-select.sh units` and runs them on the unit's one leg, rather than using reached or saved target selections ([ci.md](ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel)).
A missing unit or an expansion with no targets fails.
Whole-unit mode shows that each target ran, not that each name of its anchored `-test.run` matched a test.
`.github/scripts/go_name_lists.py` (rule 1) holds each name to a test the package declares.

The schema tests run Bun in `packages/contracts`, importing `packages/contracts/src/index.ts`.
`api_test` declares `//packages/contracts:srcs` (including its manifest and tsconfig) and
`//:bun_install_inputs` (lock, manifests, Bun version and patches).
The job's `bun install` writes `node_modules`.
`//packages/contracts:fixtures/checks-settlement/listener-rules.json` is an explicit `data` entry
with `# keep`.
The part inherits `api_test`'s data and dependencies.

