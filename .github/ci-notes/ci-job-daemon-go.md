# Notes for the daemon-go job's steps

The derivations and the history of `.github/workflows/ci-job-daemon-go.yaml`, which points into
this file. Each `# why:` line of that workflow names the section below that holds the derivation
or the record its job or step rests on. A value's own arithmetic stays beside the value.

## Why tmux setup checks the runner first

In [the timed-out daemon job](https://github.com/cybermonklabs/legion/actions/runs/47004148876/job/143906756850),
the tmux setup step lasted 74 min 15 s. The job hit its 75-minute limit while `apt-get update`
was waiting for the Azure Ubuntu mirror, before any Go test ran.
A [later run of the same job](https://github.com/cybermonklabs/legion/actions/runs/47030830316/job/143995405758)
reported that tmux was already installed, spent 5 s in the old installer, and passed.

The daemon steps call the [install-tmux action](../actions/install-tmux/action.yml).
Each step has a five-minute limit so a stalled mirror does not hold the job until its own timeout.
daemon-go-race-rest's PostgreSQL 18 install has a five-minute limit of its own.

To measure this setup on a non-draft pull request whose change Bazel's answer says reaches the daemon lane,
add [`lane:daemon_go_tests`](ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request) before
pushing the head to test. Read the start and finish of `Install tmux` in the daemon legs that run it.

## Why the race step is a job of its own

The workflow held two jobs, which ran at the same time: daemon-go-race ran the race step, and
daemon-go ran the plain step, the race-impossible step and the Stage 1 proof. The plain step's
package list is every package of the module less the race step's five (and the text checks), so
the two steps share no package and nothing orders them. Each now runs in legs
([below](#why-the-daemons-tests-run-in-legs)).

In one job their times added up. Over the 158 green daemon-go jobs of ci.yaml runs on 2026-11-22
from 13:46Z to 18:10Z (jobs API; the sample is the job list read at 18:57Z), the race step took
26.8 min at the median (36.3 at most) and the plain step 12.0 (15.0), after 1.4 min of setup, for
a job of 41.0 min. At the same time, the race job alone sets the wall time, and the second runner
costs the setup it repeats, about 1.4 min.

The split makes no test do less work. The race step's time is one package's: internal/daemon took
1,352 s of the step's 1,422 s in run 45048924209, and the four other packages of the step ended
inside it. That package's tests are where the rest of the time is.

## Why the daemon's tests run in legs

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer, and most of this module's packages run their tests one after
another. go test starts packages in the order it is given them, and the plain step gave them in
import-path order, so one long package that came late set the step's time. In merge group
45553934471 (2026-11-25, 19.1 minutes, a group that ran only the daemon's jobs):

- daemon-go took 940 s, 809 s of it the plain step. internal/store ran 542 s and ended with the
  step, so it started 267 s in, behind the packages before it. The step's 91 packages summed
  2,269 s; after internal/store the longest were internal/runtime/sandbox 287 s,
  internal/workflow 281 s and cmd/legion 276 s (job 139002010987).
- daemon-go-race took 765 s, 667 s of it the race step: internal/daemon 629 s, internal/intake
  522 s and internal/launcher 311 s, each on a core of its own (job 139002011254).
- The jobs after them were lint at 331 s and pi-legion at 279 s, so the daemon's two jobs set the
  group's time.

So each step runs in legs: one runner per leg, all at the same time.
`.github/workflows/ci-job-daemon-go.yaml` declares each runner shape as a Bazel unit
(`BAZEL_UNIT` and `BAZEL_TARGETS`), and `bazel/bazel-select.sh` splits each unit's reached test
targets across its legs in contiguous runs of equal count. The leg counts rest on these
measurements:

- **The plain step takes three legs.** Its long packages compete for the runner's cores and its
  one Postgres service. Run alone on 4 CPUs, cmd/legion keeps 1.1 cores busy, about 2.4 once its
  tests run beside each other, and internal/runtime/sandbox 1.2; internal/store,
  internal/workflow and the other long packages mostly wait on Postgres or a child, under half a
  core each, but their one Postgres service runs on the same runner. Two legs could not keep both
  apart: with cmd/legion and internal/store in one leg, cmd/legion took 421.1 s, internal/store
  440.4 s and internal/api 244.3 s; with cmd/legion alone beside three packages that need neither
  cores nor Postgres, it took 194.5 s, but the other leg then held every Postgres package, and
  internal/store took 407.4 s there and the leg 611 s of job.
- **The race step takes four legs.** internal/daemon takes three, a group of its tests each
  ([below](#why-internaldaemons-tests-run-in-three-legs)), and the other race packages one, whose
  time is internal/launcher's: 292 s, where internal/intake took 134 s with its tests beside each
  other.

The rules the legs keep under Bazel:

- **Each target runs once, in one unit.** A package added under `packages/daemon` lands in
  `//packages/daemon/...` (subtracting the race, text-check and standalone units) with no hand
  edit; `bazel/test-inventory.sh` holds every test file to a test target, and
  `.github/scripts/ci-bazel-jobs.test.sh` every test target to a unit. `bazel/bazel-select.sh`
  splits a unit's reached targets across its legs in contiguous runs of equal count with no target
  dropped, and starts only the legs that received targets.
- **Each leg runs in its unit's mode.** A unit's legs are one matrix job running
  `.github/actions/bazel-test` with the same `flags` (`--config=race`, timeouts, `--test_env`), so
  the flags are the unit's and no leg's own.
- **ci-ok reads the legs through the caller.** It needs `.github/workflows/ci.yaml#daemon-go`,
  whose result GitHub makes out of every job of this file, legs included, so no job here waits
  for the legs only to pass their result on
  ([ci.md](ci.md#a-job-split-into-legs-is-judged-through-its-caller)). Each leg also ends with the
  ci-ok report, so a leg that fails while its merge group is at the front of the queue posts the
  group's failing ci-ok without waiting for the others. A leg whose runner is lost never reaches
  that step, and a leg that fails while its group is behind the front posts nothing; in both cases
  ci.yaml's ci-ok job carries the failing verdict at the end of the run.

What it costs:

- each leg repeats its setup, about 70 s for a plain leg and 100 s for a race leg, and a leg's
  runner sits partly idle when one package sets its time, so a kind's legs use more runner
  minutes than one job did: 1,705 runner seconds (29 billed minutes) in merge group 45553934471,
  1,939 and 2,135 s (37 and 39 billed minutes) in this change's runs 45586895835 and 45601893438;

Standard runners on this public repository bill no money; the cost is runner concurrency.

## Why internal/daemon's tests run in three legs

One leg of internal/daemon alone was the race job's time: 616 s with the Postgres service's crash
safety on, where the four other race packages took 290 s together. Measured on GitHub's own
runner, in the throwaway run
[45609991742](https://github.com/cybermonklabs/legion/actions/runs/45609991742) (branch
ci/daemon-race-cpu-scratch, deleted after it), each row a job of its own on ubuntu-24.04 with
this job's Postgres service, its images and its command, and the merge group's property count:

- **The step is not CPU-bound**, so a bigger runner would buy little. Over the whole step
  (job 139190706860, 615.9 s, package 611.6 s, 1,527 of the 1,530 listed tests run) `/proc/stat`
  every 5 s reads the four vCPUs **60.4% busy** — user 35.9%, system and interrupts 24.5%,
  iowait 6.5%, steal 0 — with the 5-second intervals at a median of 66.8% and a 90th percentile
  of 82.2%, and 3 of 122 above 90%.
- **Part of the wait was the service's disk.** The same commit and command with the service's
  crash safety off (`fsync`, `full_page_writes` and `synchronous_commit`; job 139190707452) took
  **458.7 s**, and iowait fell from 6.5% to 0.5%. Every Postgres service starts with that setting
  on its `command:` line (.github/scripts/postgres-service-settings.sh).
- **The rest is test slots.** The tests' own times sum to 2,189 s over a 612 s package, a mean
  3.58 of the four slots `TestMain`'s `-parallel 4` gives, and the 65 tests that run alone sum
  69 s. More slots on the one runner did not help: at `-parallel 8` the package took 628.3 s
  (job 138480582657). So the lever is more runners, and the package is too long for one.

Three legs, not two, because the other race leg is the floor: it took 292 s of a 389 s job in
[45601893438](https://github.com/cybermonklabs/legion/actions/runs/45601893438) (job
139163705550). Splitting internal/daemon's 1,530 tests by name, as the same scratch run measured
them: two halves took 392.4 and 450.6 s (jobs 139190707040, 139190707062) and three thirds 198.0,
251.4 and 390.8 s (jobs 139190707083, 139190706503, 139190707056), each a round-robin over the
names rather than a balance. Two legs would leave internal/daemon setting the job's time; three,
balanced, model 278 s each at the crash-safety-on times they were measured with, and took
293.3, 259.6 and 218.3 s in run 45678673783, where the whole package had taken 641 s in one leg.

The groups are `packages/daemon/internal/daemon/test_groups.bzl`, each group but the last a
`go_test_part` target (`bazel/go/defs.bzl`) with an anchored `-test.run` of its names, while the
package's own `daemon_test` skips the earlier groups so it runs the last group and any test added
later without a hand edit:

- **Each test runs once, in one group, and a new test lands in the last group.** Every
  `test_groups.bzl` name is held to a real test of the package by
  `.github/scripts/go_name_lists.py` (rule 1, run in `.github/scripts/ci-bazel-jobs.test.sh`), and
  rule 4 holds every `-test.skip` name to another target's `-test.run` in the same package. Each
  group's regex stays below Linux's 131,072-byte argument cap.
- **A group's `-test.run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with
  another's runs in its own target only, and each test's subtests run with it.

To rebalance, move test names between groups in `packages/daemon/internal/daemon/test_groups.bzl`
based on each target's test times in the `bazel-bep-daemon-go-*` artifacts' `test.xml` and
`test.log` files (each Go test runs with `-test.v=test2json` under `--config=ci`).

## Why the check-states tests run in a job of their own

A check of an issue's Verification document can carry a `ci_check`: the name of the CI job whose
check run at a pull request's head is the check's proof, read under that name at every head. The
legs' names are no such name: `bazel/bazel-select.sh` splits a unit's reached targets across its
legs in contiguous runs, so the leg that runs a target, `daemon-go (leg 2)` or
`daemon-go-race (daemon 3)`, depends on which other targets the change reaches.

So `daemon-go-check-states`, named `daemon-go (check states)`, runs on one runner the tests such
checks name, each a `go_test_part` (`bazel/go/defs.bzl`) of its package's target with an anchored
`-test.run` of their names:

- **`daemon-go/check-states`**, under the plain legs' build and flags:
  - `//packages/daemon/internal/record:record_check_states_test`, the newest state of each check at
    each head and the migration that removes verdicts from stored notices
    (`TestTheDaemonKeepsTheNewestStateOfEachCheckAtEachHead`,
    `TestPhaseVerdictGoneMigrationStripsTheVerdictFromStoredNotices`).
  - `//packages/daemon/internal/api:api_check_states_test`, the tester's only Dispatch read and
    the phase completion's verdict boundary
    (`TestTheTesterMoveReadsNothingOfDispatchButTheHandoff`,
    `TestAPhaseCompletionCarriesNoVerdict`).
  - `//packages/daemon/internal/workflow:workflow_check_states_test`, the state-driven testing
    move, the tested head, both settings for CI checks, testing steps, an early failing state and
    lower-case canonical repository keys without stale-name or unrelated-repository fallback
    (`TestOnlyTheStateEventMovesTheTester`, `TestTheMoveReadsTheStatesAtTheTestedHead`,
    `TestJudgeStates`, `TestTheTestingMoveStateTable`, `TestATestingStepPassesWhenItsChecksPass`,
    `TestAFailStateBeforeTheTesterCompletesStartsNothing`,
    `TestTheTestingMoveWaitsForCanonicalRepositoryStates`,
    `TestTheTestingMoveReadsTheCanonicalRepositoryKey`).
- **`daemon-go/check-states-race`**, under `--config=race` as the race legs run:
  - `//packages/daemon/internal/intake:intake_check_states_test`, the decode of the check-state
    event (`TestTheIntakeDecodesACheckStateChangedEvent`).
  - `//packages/daemon/internal/daemon:daemon_check_states_test`, the boot's catch-up of missed
    state events, its resumption page by page and the daemon's testing-move setting
    (`TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed`,
    `TestTheCheckStatesCatchUpResumesPageByPage`,
    `TestTheDaemonWiresTheTestingMoveToReadEveryCheck`).

No test leaves its leg: a part skips nothing of its package's target, so `record_test`,
`api_test`, `workflow_test` and `intake_test` still run those tests.
The daemon's ordinary groups keep both boot tests in group 2, the testing-move wiring test in
group 1 and `TestATestingMoveResumesAnInterruptedStatesRead` in group 2.
Each target is in one unit alone.
`daemon-go/legs` subtracts the record, API and workflow parts from `//packages/daemon/...`;
it subtracts the intake and daemon packages whole already, and the race units name their
targets one by one.
The graph, the fail-open term and the existing lane terms still select the outer `daemon-go` caller in `.github/workflows/ci.yaml`.
Whenever that caller runs, this fixed-name job runs without another test of its units' presence in `bazel_units`.
A later component can inherit a check's `ci_check` while its own diff reaches none of these units' proof targets.
The named check run must still prove that check at the current head.
A skipped job or an earlier head's pass is no proof at the current head.
Both proof steps use `whole-unit: 'true'` and run every declared target in their unit, plain and race, regardless of the reached subset.
The job's setup is what those tests read in their legs.
The ceiling check, tmux, jj, Oh My Pi and the NATS images always run in this job because its race tests boot the daemon, as `daemon-go-race-legs` does.
