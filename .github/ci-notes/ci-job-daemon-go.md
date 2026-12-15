# Notes for the daemon-go job's steps

The derivations and the history of `.github/workflows/ci-job-daemon-go.yaml`, which points into
this file. Each `# why:` line of that workflow names the section below that holds the derivation
or the record its job or step rests on. A value's own arithmetic stays beside the value.

## Why the push recorder is built before Bazel setup

`daemon-go-legs` installs the leak guard's pinned strace recorder through [the install-strace action](../actions/install-strace/action.yml).
The installer builds the verified original strace 6.8 archive with only the upstream `next_event` C correction.
The action exports its absolute path as `LEGION_PREPUSH_STRACE` and puts its `bin` directory first on `PATH`.
It must precede `setup-bazel`: the runtime-input census includes `strace` and hashes that binary and its resolved shared libraries into `LEGION_RUNNER_TOOLS`.
The explicit path and the census must identify the same recorder.
The race jobs do not consume the recording harness and keep their setup unchanged.

The action restores an exact source/recipe/platform key and checks `install-identity.json` against the actual binary on a hit.
A miss builds before the tests, so a pull request works before main has filled a new key.
The platform is in the key ([its fields](ci-caches.md#the-prepush-strace-recorder)), and the build is reproducible within one platform, so every cold leg of one image puts the same binary hash into `LEGION_RUNNER_TOOLS`.
Each image rollout therefore builds from source until main's fill saves that platform's key.
There is one Launchpad archive source, using the verified Ubuntu-download pattern rather than a `.github/ci-tools.yaml` release-asset row.
See [the cache fill](ci-caches.md#the-prepush-strace-recorder) and [the local prerequisite](../../docs/testing/prepush-strace-recorder.md).

The action runs once per selected plain leg and adds no test job.
Pull-request placement admits plain leg 2, while merge-group, scheduled and full dispatch runs can request all three plain legs.
Cold: 48 s build, 49 s step (run 49158445475, job 151222215157). The warm restore and `--check` are unmeasured until `main`'s fill saves the key.
Standard `ubuntu-24.04` runners on this public repository bill $0/day.

## Why tmux setup checks the runner first

In [the timed-out daemon job](https://github.com/cybermonklabs/legion/actions/runs/47004148876/job/143906756850),
the tmux setup step lasted 74 min 15 s. The job hit its 75-minute limit while `apt-get update`
was waiting for the Azure Ubuntu mirror, before any Go test ran.
A [later run of the same job](https://github.com/cybermonklabs/legion/actions/runs/47030830316/job/143995405758)
reported that tmux was already installed, spent 5 s in the old installer, and passed.

The daemon steps call the [install-tmux action](../actions/install-tmux/action.yml).
Each step has a five-minute limit so a stalled mirror does not hold the job until its own timeout.
daemon-go-race-rest's PostgreSQL 18 install has a five-minute limit of its own.

To measure this setup, read the start and finish of `Install tmux` in the daemon legs that run it.
On a pull request plain leg 2 and the reached pull-request jobs are admitted; merge groups request every eligible daemon leg.

## Why the PostgreSQL installer avoids the LLVM dependency chain

The launcher's `TestPGDisk` tests start real PostgreSQL 18 clusters with the worker image's `packages/daemon/docker/legion-testpg`.
That script preloads `pg_textsearch` and creates both `vector` and `pg_textsearch` in `template1` before a test gets its database.
The host installer keeps PostgreSQL 18 and pgvector from PGDG and builds pg_textsearch from `packages/daemon/docker/worker.Dockerfile#PG_TEXTSEARCH_COMMIT`.

PGDG's `postgresql-server-dev-18` package depends on `clang-19` and `llvm-19-dev` even when a build passes `with_llvm=no`.
That flag disables PGXS's LLVM bitcode build and install targets, not apt's dependency resolution.
The installer downloads the development package at the installed server's exact version with `apt-get download`, which checks the package against the same signed PGDG index as an install.
It extracts the package into its temporary source directory and passes that tree's `includedir_server` to both make calls.
No development package is registered with unsatisfied dependencies, and the temporary tree is removed on exit.

`postgresql-client-18`, already required by the server, supplies the versioned `pg_config` and PGXS makefiles.
`build-essential` supplies the GCC toolchain those makefiles select.
`libpq-dev` supplies their internal client headers and is installed normally; the server and its dependencies supply the development package's remaining runtime requirements.
Only the development package's unused Clang/LLVM dependency chain is left out.

`legion-testpg check` reports the server version and the two extension control files; it does not prove that a cluster can load them.
Runtime proof is the real `newPGDiskRig` setup in `testpg_disk_test.go`, which runs `legion-testpg ensure`, including both `CREATE EXTENSION` operations, before the named tests run.
Missing programs or extensions fail those tests on GitHub Actions rather than skipping them.

## Why the race step is a job of its own

The workflow held two jobs, which ran at the same time: daemon-go-race ran the race step, and
daemon-go ran the plain step, the race-impossible step and the Stage 1 proof. The plain step's
package list is every package of the module less the race steps' (and the text checks), so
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
`.github/ci/configurations.json` declares each runner shape as a configured population, and
`bazel-shards plan` assigns each unit's full sorted target list to contiguous legs before graph
reach or pull-request placement. The leg counts rest on these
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
- **The race step takes nine legs.** internal/daemon takes seven, a group of its tests each
  ([below](#why-internaldaemons-tests-run-in-seven-legs)), cmd/legion an eighth of the same unit
  ([below](#why-cmdlegion-and-internalrolefile-run-under-the-race-detector)), and the other race
  packages one, whose time is internal/launcher's: 292 s, where internal/intake took 134 s with
  its tests beside each other.

The rules the legs keep under Bazel:

- **Each target runs once in a pull-request or merge-group profile**, but internal/rolefile's,
  which runs plain in a leg a pull request runs and under the detector in the merge group
  ([below](#why-cmdlegion-and-internalrolefile-run-under-the-race-detector)). The daily run admits
  both profiles and runs the targets in each mode. A package added under `packages/daemon` lands in
  `//packages/daemon/...` (subtracting the race, text-check and standalone units) with no hand
  edit; `bazel/test-inventory.sh` holds every test file to a test target, and
  `.github/scripts/ci-bazel-jobs.test.sh` every test target to a configured population.
  `bazel-shards plan` assigns each unit's full sorted targets across its legs in contiguous runs of
  equal count before reach/placement filtering, so withheld labels never migrate into fast siblings.
- **Each leg runs in its unit's mode.** A unit's legs are one matrix job running
  `.github/actions/bazel-test` with the same `flags` (`--config=race`, timeouts, `--test_env`), so
  the flags are the unit's and no leg's own.
- **ci-ok reads the legs through the caller.** It needs `.github/workflows/ci.yaml#daemon-go`,
  whose result GitHub makes out of every job of this file, legs included.
  The producers run independently; only the stable memory-guard, workflow-regression and
  held-merge-close case proofs wait for the plain legs.
  Each judges the selected legs' artifacts and every case its declaration in
  `.github/ci/stable-proofs.json` requires, without running tests again, and refuses a producer
  matrix whose result is not success.
  Each producer leg ends with the ci-ok report, so a leg that fails while its merge group is at
  the front of the queue posts the group's failing ci-ok without waiting for the others.
  A leg whose runner is lost never reaches that step, and a leg that fails while its group is
  behind the front posts nothing; in both cases ci.yaml's ci-ok job carries the failing verdict
  at the end of the run.
  The stable proofs have no report step of their own, matching the component-input proof's convention.

What it costs:

- each leg repeats its setup, about 70 s for a plain leg and 100 s for a race leg, and a leg's
  runner sits partly idle when one package sets its time, so a kind's legs use more runner
  minutes than one job did: 1,705 runner seconds (29 billed minutes) in merge group 45553934471,
  1,939 and 2,135 s (37 and 39 billed minutes) in this change's runs 45586895835 and 45601893438;

Standard runners on this public repository bill no money; the cost is runner concurrency.

## Why internal/daemon's tests run in seven legs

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

The remaining group was later split in two using `test.xml` from pull-request runs
[49403216533](https://github.com/cybermonklabs/legion/actions/runs/49403216533) and
[49417230973](https://github.com/cybermonklabs/legion/actions/runs/49417230973). For each
recorded top-level test, the larger duration was weighted at its full duration if serial and
one twelfth if parallel. The extracted 32 tests model 336 s and the measured remainder 334 s;
both original runs timed out, so missing cases and their durations are not in that estimate.
The extracted group's longest measured parallel test alone took 241 s. These are models,
not measured job times or a 90th percentile.

The four-share pull-request run
[49425998363](https://github.com/cybermonklabs/legion/actions/runs/49425998363) took 10m08s,
8m37s, 11m35s and 14m18s; its last test binary timed out. A fifth group moves 15 measured tests
from the last two groups, and two long parallel tests move from group 1 to group 2. The same
serial-plus-parallel/12 model over that run gives 260 s, 251 s, 207 s, 246 s and 281 s before
setup. The timed-out run may have omitted tests, and observed job time also includes setup,
build and cleanup.

In the five-share control run
[49432068402](https://github.com/cybermonklabs/legion/actions/runs/49432068402), the catch-all
passed in 14m45s, with 526.382s of test execution. Its 1,507 measured top-level tests split
into 729 names already in the final group and 778 unlisted names. The same model gives 85s for
the named group and 284s for the unlisted remainder, before setup. The named group is now its
own target; the unlisted remainder stays the catch-all. These model values are not job times or
90th percentiles.

In the six-share control run
[49438285896](https://github.com/cybermonklabs/legion/actions/runs/49438285896), shares 3 and 6
passed in 11m36s and 11m49s. Twelve tests move from those shares to a seventh group. The
serial-plus-parallel/12 model of the recorded tests gives 210s, 225s and 203s for the two
remainders and the new group, before setup. The longest moved parallel test took 134s; the new
group's serial work plus that test is at least 276s. The seven-share job times and their 90th
percentile remain to be measured.

The six named groups are in `packages/daemon/internal/daemon/test_groups.bzl`, each with a
`go_test_part` target (`bazel/go/defs.bzl`) and an anchored `-test.run` of its names. The package's
own `daemon_test` skips those groups and runs every test added later without a hand edit:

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

## Why cmd/legion and internal/rolefile run under the race detector

Both ran only in the plain legs until a local `go test -race` of each found a defect no CI run
could: a data race in `legion gh`'s call record, where a visibility read's relay read the call's
kind while the read was recorded (`packages/daemon/cmd/legion/gh_visibility.go#guardReads`), and
`TestRemoveTreeOfADeepTreeHoldsItsMemoryBound` allocating 46 MB against its 32 MiB bound, because
`os`'s directory-buffer pool drops one return in four under the detector
(`packages/daemon/internal/rolefile/rolefile.go#walk`).
`TestARequestTheRelayObservesWhileTheReadIsRecordedIsNoDataRace` reproduces the race in every run
under the detector, and in none without it. The memory bound failed only under the detector at the
walk before `walk`, and catches a buffer made for every directory with or without it. So both run
under the detector. Neither carries a `!race` test.

cmd/legion left the plain unit: it ran in plain leg 1, which `.github/ci/pull-request-held-back.json`
holds for the merge group, so a pull request ran none of its tests before the move either.
internal/rolefile stays in the plain unit too, the one target of the job in two units: it runs in
plain leg 2, which a pull request runs (run 49052256439 of #9320, job 150884372273,
`rolefile_test PASSED in 3.9s`), so a pull request keeps its result, and its race run in the merge
group costs about 6 s more. Leg 1 lost cmd/legion and the split by count went from 35, 34 and 34
targets to 34 each, so each plain leg holds what it held before, less cmd/legion.

internal/rolefile joined `.github/ci/configurations.json#daemon-go/race`, run by
`daemon-go-race-rest`. cmd/legion first joined it too, and in the first run with both
(dispatched run [49050196560](https://github.com/cybermonklabs/legion/actions/runs/49050196560),
job 150878515503) the race step took 654 s: legion_test 421.2 s, rolefile_test 6.0 s, and
launcher_test 572.4 s, where main's daily runs of 2026-12-09 to 12 took 433.4 to 488.1 s. That left
the job 0.6 of its 45 minutes by the workflow's limit derivation, and a merge group that ran past
it would hold the queue. So cmd/legion runs instead in a leg of its own of
`.github/ci/configurations.json#daemon-go/race-daemon`, whose job, `daemon-go-race-legs`, has the
setup its tests need and a 75-minute limit: its label sorts before internal/daemon's seven, and
`bazel-shards plan` gives each of the unit's eight labels a leg of its own
(`tools/bazelci/cmd/bazel-shards/plan.go#share`). It costs one more runner a merge group. In the
run that measured it (dispatched run
[49056737079](https://github.com/cybermonklabs/legion/actions/runs/49056737079)), that leg's race
step took 524 s (legion_test 429.8 s, job 150899253753) and `daemon-go-race-rest`'s 507 s
(launcher_test 431.0 s, rolefile_test 6.3 s, job 150899253470), within the 502 to 562 s of main's
four daily runs; the workflow gives each job's limit derivation.

The step can fail for both defects: in dispatched run
[49047795209](https://github.com/cybermonklabs/legion/actions/runs/49047795209) (job
150870000577), of a throwaway branch with both fixes reverted and the move kept, legion_test failed
with the race report of `guardReads` against `countRequest`, and rolefile_test failed its bound,
allocating 45,605,704 heap bytes and growing the stack 8,454,144 bytes.

## Why the race packages' tests run without the detector on pull requests

Before the pull-request jobs, no pull-request job ran the race units' targets: internal/daemon's
groups, cmd/legion, and the intake, launcher, sessionproxy, shimwire and admission operation tests.
Both race jobs take more than the 10 minutes a pull-request job may take, so
`.github/ci/pull-request-held-back.json` holds them, and a defect in their targets showed first in
a merge-train group, which then failed for every member. Group 82 (run
[49357382953](https://github.com/cybermonklabs/legion/actions/runs/49357382953)) failed on
#9496's new stream event, which `TestEveryStreamEventMapsToItsSuperviseEvent` refused in 0.13 s.

`daemon-go-pr-legs` and `daemon-go-pr-rest` run the same targets on a pull request, with no
detector, less internal/rolefile, which a plain leg already runs:

- **The merge group still runs each test once.** The units `daemon-go/pr-daemon` and
  `daemon-go/pr-rest` hold the targets of `daemon-go/race-daemon` and `daemon-go/race`, less
  internal/rolefile's, and their configurations carry the `pull-request` profile: `bazel-shards
  plan` admits them on a pull request, filtered by the change's reach as every unit is, and on the
  daily run, and never in a merge group, where the race units run the same targets under the detector.
- **The race jobs stay held.** Each keeps its own `github.event_name != 'pull_request'` guard and
  its whole-job entry in the held-back file, so ci-ok still names them as not run at a pull
  request's head. The pull-request jobs are no hold, and their gates read their own units.
- **A target added to a race unit is added to its pull-request unit.**
  `//tools/bazelci/configurations:configurations_test`, run by `ci-filters`, refuses a missing
  target or an empty pair of lists. Rule 3 of `.github/scripts/go_name_lists.py` also counts no
  pull-request unit as the plain run of a test that only a plain build runs, since no merge group
  runs it. internal/rolefile is the exception: it runs plain in `daemon-go-legs`, so a pull request
  already has its result and no pull-request unit mirrors it.
- **The jobs use their race twins' setup.** Shared steps, services and script bodies use YAML
  aliases, so the plain run has the same services, tools and images.
- **internal/daemon's parallel test limit is 12.** Its `TestMain` defaults to 4. On the shared
  devbox, `TestALeftPodWhoseSandboxIsGoneIsPassedOverWithNoRead` took 100.4 s without the
  detector at a load of about 800; it took 437.7 s under the detector in group 82's race share 1.
  These runs used different machines and loads. They do not establish CPU use or the
  pull-request job's 90th percentile; the job's runs must measure its time and reliability.

A pull request keeps no catch of the race detector itself: a data race still shows first in the
merge group.

## The held-merge-close proof

`daemon-go / unit daemon/held-merge-close` is the native check of `.github/workflows/ci-job-daemon-go.yaml#unit-held-merge-close`.
It consumes the declared unit `daemon-go/legs`: every planned leg must pass, and `//packages/daemon/internal/workflow:workflow_test` must report every case listed in `.github/ci/stable-proofs.json#held-merge-close` as passed.
Those cases cover the owning architect's done on a merged child held with its task stopped, together with the existing close and merge paths.
The proof selects no tests and runs none a second time.

Each leg of `daemon-go-legs` reads the same configured plan through `.github/actions/ci-unit-result` in plan mode.
The `held_merge_close` output reports whether that plan selected the proof's target; the separate `memory_guard_kill_retry` and `workflow_regression` outputs report the memory-guard and workflow-regression proofs' plan states.
A run whose `changes` job failed has no configured plan to read, so all three plan steps read none and all three proof jobs stay skipped while the producers run on all their legs.
An unreadable or invalid plan under successful `changes`, including `planner_failed` not set to `false`, fails the producer.

On a pull request, the planner omits the legs that `.github/ci/pull-request-held-back.json` holds back.
If the admitted legs omit `workflow_test`, the proof's plan is absent and its job is skipped, which proves nothing.
A merge group requests every eligible leg, so a run that selects that target supplies the stable proof's result.
A new workflow test is outside this proof until its name is added to the declaration; a listed test that is renamed or removed fails the proof in each run that selects `workflow_test`.

The consumer evaluates the producer's artifacts through `.github/actions/ci-unit-result`, with the caller's changes and the producer matrix's result.
Its five-minute job limit covers checkout, artifact downloads and evidence evaluation, not test execution.
The job posts no separate check run: its native job result is the proof, and the called workflow's combined result includes its failure.

`.github/scripts/ci-ok.test.sh` recognizes an evidence-only consumer by its evaluator, proof, dependency and plan condition.
It holds no unit, waits for one producer in its file, and runs on `!cancelled() && needs.<producer>.outputs.<output> == 'planned'`, where that output is the producer's plan state for the proof it evaluates.
Its steps may only check out the repository and, as its last step, run the evaluator with that proof, the caller's changes and that producer's result.

