# Notes for the daemon-go job's steps

The derivations and the history of `.github/workflows/ci-job-daemon-go.yaml`, which points into
this file.
Each `# why:` line of that workflow names the section below that holds the derivation
or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Why tmux setup checks the runner first

In [the timed-out daemon job](https://github.com/cybermonklabs/legion/actions/runs/47004148876/job/143906756850),
the tmux setup step lasted 74 min 15 s.
The job hit its 75-minute limit while `apt-get update`
was waiting for the Azure Ubuntu mirror, before any Go test ran.
A [later run of the same job](https://github.com/cybermonklabs/legion/actions/runs/47030830316/job/143995405758)
reported that tmux was already installed, spent 5 s in the old installer, and passed.

The daemon steps call the [install-tmux action](../actions/install-tmux/action.yml).
Each step has a five-minute limit so a stalled mirror does not hold the job until its own timeout.
Race leg 4 still runs its separately bounded PostgreSQL setup.

To measure this setup on a non-draft pull request whose changed paths select the daemon lane,
add [`lane:daemon_go_tests`](ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request) before
pushing the head to test.
Read the start and finish of `Install tmux` in the daemon legs that run it.

## Why the race step is a job of its own

The workflow held two jobs, which ran at the same time: daemon-go-race ran the race step, and
daemon-go ran the plain step, the race-impossible step and the Stage 1 proof.
The plain step's
package list is every package of the module less the race step's five (and the text checks), so
the two steps share no package and nothing orders them.
Each now runs in legs
([below](#why-the-daemons-tests-run-in-legs)).

In one job their times added up.
Over the 158 green daemon-go jobs of ci.yaml runs on 2026-11-22
from 13:46Z to 18:10Z (jobs API; the sample is the job list read at 18:57Z), the race step took
26.8 min at the median (36.3 at most) and the plain step 12.0 (15.0), after 1.4 min of setup, for
a job of 41.0 min.
At the same time, the race job alone sets the wall time, and the second runner
costs the setup it repeats, about 1.4 min.

The split makes no test do less work.
The race step's time is one package's: internal/daemon took
1,352 s of the step's 1,422 s in run 45048924209, and the four other packages of the step ended
inside it.
That package's tests are where the rest of the time is.

## Why the daemon's tests run in legs

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer, and most of this module's packages run their tests one after
another.
go test starts packages in the order it is given them, and the plain step gave them in
import-path order, so one long package that came late set the step's time.
In merge group
45553934471 (2026-11-25, 19.1 minutes, a group that ran only the daemon's jobs):

- daemon-go took 940 s, 809 s of it the plain step.
  internal/store ran 542 s and ended with the
  step, so it started 267 s in, behind the packages before it.
  The step's 91 packages summed
  2,269 s; after internal/store the longest were internal/runtime/sandbox 287 s,
  internal/workflow 281 s and cmd/legion 276 s (job 139002010987).

- daemon-go-race took 765 s, 667 s of it the race step: internal/daemon 629 s, internal/intake
  522 s and internal/launcher 311 s, each on a core of its own (job 139002011254).

- The jobs after them were lint at 331 s and pi-legion at 279 s, so the daemon's two jobs set the
  group's time.

So each step runs in legs: one job per leg, all at the same time, each over the packages
`.github/go-legs.yaml` lists for it, longest first.
The first split ran the plain step in two legs:
leg 1 was internal/store, whose 542 s set its time, beside the next three, each on a core of its
own; leg 2 was the other 87 packages, about 880 s of package time over four cores, and ran alone
the steps no leg splits: the race-impossible tests, the forced-order tests and Stage 1, 57 s in
that job, and the shape gate of internal/api stamped with main's merge order, added since (4 s
with its stamp in job 139602068850).
internal/daemon takes three race legs, a group of its tests
each ([below](#why-internaldaemons-tests-run-in-three-legs)); race leg 4 is the other four
packages, whose time is internal/launcher's (292 s in run 45601893438; internal/intake took 134 s
there, its tests now beside each other).
The longest leg was then plain leg 1, internal/store's:
506 s of job in run 45678673783, against 463 s for the longest race leg (a group of
internal/daemon) and 385 s for race leg 4, where the merge group had waited 940 s for daemon-go.

Those legs put the packages that compete for the runner's cores in one leg.
In the ten green merge
groups that ran the legs from 20:27Z to 22:55Z on 2026-11-25 (runs 45695186634 to 45717072988),
plain leg 1 took a median 578 s of job and leg 2 376 s; in leg 1, cmd/legion took a median 432 s,
internal/store 274 s, internal/runtime/sandbox 156 s (its tests in parallel since #5507) and
internal/workflow 156 s.
Run alone on 4 CPUs, each with its CPU over its time (build-cluster Jobs
legion-ci-cmdlegion-4jtkm and -tl98h), cmd/legion keeps 1.1 cores busy, about 2.4 once its tests
run beside each other (#5514), and internal/runtime/sandbox 1.2; internal/store, internal/workflow
and the other long packages mostly wait on Postgres or a child, under half a core each, but their
one Postgres service runs on the same runner.
Two legs could not keep both apart.
With
cmd/legion's tests beside each other and internal/store beside it in one leg, cmd/legion took
421.1 s, internal/store 440.4 s and internal/api 244.3 s (run 45731654069, job 139616724747).
With cmd/legion alone beside three packages that need neither cores nor Postgres, it took 194.5 s,
but the other leg then held every Postgres package, and internal/store took 407.4 s there and the
leg 611 s of job (run 45737777272, jobs 139637308654 and 139637308512).
So the plain step ran in
three legs, a runner each: cmd/legion with internal/leakguard, internal/record and
internal/repocache; internal/store with the small packages and the steps no leg splits; and
internal/workspace, internal/runtime/sandbox, internal/workflow, internal/admit, internal/api and
the rest, about 874 s of package time over four cores.

In pull-request run 48020516498, at 3049ccafabe55b94ee5568afad668ababcccc29a, the package totals
of the legs' `daemon-unit.jsonl` were internal/workflow 504.837 s, internal/admit 391.252 s,
internal/runtime/sandbox 276.348 s, internal/api 257.220 s and internal/workspace 199.806 s in leg
3, internal/store 244.604 s in leg 2 and cmd/legion 231.256 s in leg 1.
Leg 1 of that run failed: internal/leakguard failed after 72.124 s, a failed diagnostic and not a
weight; its pass in merge-group run 47992901308, at 60bb598a, took 196.509 s.
From those times the plain legs are:
leg 1 is internal/workflow and cmd/legion with internal/leakguard, internal/repocache and
internal/record; leg 2 is internal/workspace with the small packages and the race-impossible
tests, the session client's left-setting test (a step of its own, which runs that test of
internal/ompsessions by name with -v so that its summary line reaches the log), the forced-order
tests and Stage 1; leg 3 is internal/admit, internal/runtime/sandbox, internal/api,
internal/store and the rest, and the stamped shape gate, which reuses the test build of
internal/api that leg 3's plain step compiled.
internal/workflow, which mostly waits on Postgres, can slow cmd/legion beside it, as
internal/store did above.
The times are of the old head and base, on the old PostgreSQL image, before the tests,
migrations and pg_textsearch that main brought at ce5e30e7, and no run has timed these legs:
whether any leg is shorter is unmeasured until the corrected head runs.

The rules the legs keep:

- **Each package runs once, in one place.**
  A place is one leg, or, for a package split by test
  name as internal/daemon is in three race legs, one group of its tests in each of several legs
  of one job ([below](#why-internaldaemons-tests-run-in-three-legs)), every test in one group.
  `.github/scripts/go_legs.py`, which each leg's go test step runs for its packages, compares the
  file with `go list ./...` first and fails the step, naming each, when a package is in two
  places, or when a place names no package.
  It also takes how many legs the job's matrix runs
  (`strategy.job-total`) and fails when the file's legs are not exactly those, since a leg the
  file has and the matrix does not launch runs in no job, and when a leg lists no package, since
  xargs would then run go test on the module's root.
  A package the file names in no place runs in
  the last leg of the job the module's `unlisted` names (daemon-go), and every leg warns, naming
  it: daemon-go runs in the merge queue and not on a pull request without its label, so a pull
  request that added a package and no line would otherwise pass its own run and fail every leg of
  the group, and the queue would rebuild every group behind it.
  An entry without `unlisted`, or
  one naming no job whose last leg runs whole packages, fails every leg.
  The gate's Run for the
  plain legs names the module's packages as `go list ./...` prints them, not as the file lists them
  (`.github/scripts/ci_job_reads.py#leg_run_packages`), so a change to only an unlisted package's
  test files starts daemon-go too.
  `.github/scripts/go-legs.test.sh`, in the test job, holds those readings, and one case adds a
  package and finds it in exactly one leg.
  A leg sees only its own job's legs, so a package filed
  under a job key no matrix job runs would pass every leg and run in none:
  `.github/scripts/ci_job_reads.py#hold_daemon_legs`, which the changes and ci-filters jobs import,
  refuses any key but daemon-go, daemon-go-race, `elsewhere` and `unlisted`, and an `unlisted` that
  is not daemon-go, and check-ci-filters.test.sh holds that.

- **Each leg runs in its step's mode.**
  A kind's legs are one matrix job with one step text, so
  -race, -skip and -timeout are the step's and no leg's own.

- **ci-ok reads the legs through the caller.**
  It needs `.github/workflows/ci.yaml#daemon-go`,
  whose result GitHub makes out of every job of this file, legs included, so no job here waits
  for the legs only to pass their result on
  ([ci.md](ci.md#a-job-split-into-legs-is-judged-through-its-caller)).
  Each leg also ends with the
  ci-ok report, so a leg that fails while its merge group is at the front of the queue posts the
  group's failing ci-ok without waiting for the others.
  A leg whose runner is lost never reaches
  that step, and a leg that fails while its group is behind the front posts nothing; in both cases
  ci.yaml's ci-ok job carries the failing verdict at the end of the run.

- **Rebalance from the legs' own times.**
  Each leg's log prints `ok <package> <seconds>s`.
  When
  a package's time moves, move packages between legs so no leg is longer than it has to be, and
  keep each leg's longest first.

What it costs:

- each leg repeats its setup, about 70 s for a plain leg and 100 s for a race leg, and a leg's
  runner sits partly idle when one package sets its time, so a kind's legs use more runner
  minutes than one job did: 1,705 runner seconds (29 billed minutes) in merge group 45553934471,
  1,939 and 2,135 s (37 and 39 billed minutes) in this change's runs 45586895835 and 45601893438;

Standard runners on this public repository bill no money; the cost is runner concurrency.

## Why internal/daemon's tests run in three legs

One leg of internal/daemon alone was the race job's time: 616 s with the Postgres service's crash
safety on, where the four other race packages took 290 s together.
Measured on GitHub's own
runner, in the throwaway run
[45609991742](https://github.com/cybermonklabs/legion/actions/runs/45609991742) (branch
ci/daemon-race-cpu-scratch, deleted after it), each row a job of its own on ubuntu-24.04 with
this job's Postgres service, its images and its command, and the merge group's property count:

- **The step is not CPU-bound**, so a bigger runner would buy little.
  Over the whole step
  (job 139190706860, 615.9 s, package 611.6 s, 1,527 of the 1,530 listed tests run) `/proc/stat`
  every 5 s reads the four vCPUs **60.4% busy** — user 35.9%, system and interrupts 24.5%,
  iowait 6.5%, steal 0 — with the 5-second intervals at a median of 66.8% and a 90th percentile
  of 82.2%, and 3 of 122 above 90%.

- **Part of the wait was the service's disk.**
  The same commit and command with the service's
  crash safety off (`fsync`, `full_page_writes` and `synchronous_commit`; job 139190707452) took
  **458.7 s**, and iowait fell from 6.5% to 0.5%.
  That is #5515's change, which every Postgres
  service now starts with on its `command:` line (.github/scripts/postgres-service-settings.sh),
  and the 537 s this package takes in go-legs.yaml is a median with it.

- **The rest is test slots.**
  The tests' own times sum to 2,189 s over a 612 s package, a mean
  3.58 of the four slots `TestMain`'s `-parallel 4` gives, and the 65 tests that run alone sum
  69 s.
  More slots on the one runner did not help: at `-parallel 8` the package took 628.3 s
  (job 138480582657).
  So the lever is more runners, and the package is too long for one.

Three legs, not two, because the other race leg is the floor: it took 292 s of a 389 s job in
[45601893438](https://github.com/cybermonklabs/legion/actions/runs/45601893438) (job
139163705550).
Splitting internal/daemon's 1,530 tests by name, as the same scratch run measured
them: two halves took 392.4 and 450.6 s (jobs 139190707040, 139190707062) and three thirds 198.0,
251.4 and 390.8 s (jobs 139190707083, 139190706503, 139190707056), each a round-robin over the
names rather than a balance.
Two legs would leave internal/daemon setting the job's time; three,
balanced, model 278 s each at the crash-safety-on times they were measured with, and took
293.3, 259.6 and 218.3 s in run 45678673783, where the whole package had taken 641 s in one leg.

The groups are `.github/go-legs/packages/daemon/internal/daemon.yaml`, each group number to the
tests its leg runs, and the rules they keep are the legs' rules above, with three more:

- **Each test runs once, in one group, and a stale list does not stop a leg.**
  Before a leg runs,
  `.github/scripts/go_legs.py` lists the package's tests as that leg builds them
  (`go test -list .` under the step's own build flags, `-race` here, which decide which tests
  exist at all).
  It is an **error**, and the leg prints nothing, when a test is in two groups,
  when a group would run no test (the file gives it none, or every name it gives has gone from
  the package), when a group's pattern is over `PATTERN_LIMIT`, 100,000 bytes (Linux takes
  131,072 bytes in one argument, and the step's own words need room under it), when the groups
  the job's legs run and the groups the file has are not the same set, and when one leg runs a
  group beside another package, whose tests the group's `-run` would choose too: each of those
  would run a test twice, or run nothing.
  It is a
  **warning** when the list has merely gone stale against the source: a test no group names runs
  in `sorted(groups)[zlib.crc32(name) % len(groups)]`, the same group in every leg, and a group
  name the listing does not print matches nothing.
  That is deliberate.
  Over the seven days to
  2026-11-25, 61 of the 115 commits to main that touched `packages/daemon/internal/daemon/`
  changed its set of top-level tests — about nine pull requests a day — and a hand-edited list
  would have stopped each of them in three legs, after their setup, compile and listing, for
  nothing the exactly-once rule needs.
  `.github/scripts/go-legs.test.sh` holds each error, each
  warning and the placement, and holds the anchoring below by running the real `go test` the leg
  prints.

- **A group's `-run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with another's
  runs in its own leg only, and each test's subtests run with it.
  A leg that runs a group runs
  that package alone: a `-run` reaches every package of its `go test`, so a group beside another
  package would choose that package's tests too, and go_legs.py refuses it.

- **A test another job runs is in no group.**
  The file's `elsewhere` names each such test with
  that job: here the plugin-pack job's three tests, `.github/scripts/ci_job_reads.py`'s
  PLUGIN_PACK_TESTS.
  go_legs.py leaves a test named there out of every group's `-run`.
  It is an
  **error** when a group names such a test too, which would run it in both jobs, and a **warning**
  when `elsewhere` names a test the listing does not print.
  go_legs.py reads the file only in a
  race leg, which a pull request without the daemon lane's label does not run, so
  `.github/scripts/ci_job_reads.py#hold_plugin_pack_elsewhere`, which the changes and ci-filters
  jobs import, refuses an `elsewhere` that is not exactly that list, each test to plugin-pack, a
  group that names one of them, and race legs that run internal/daemon whole, since such a leg
  prints no `-run` and runs every test.
  `.github/scripts/go_legs_groups.py` keeps the file's
  `elsewhere` when it writes the file again.
  The step leaves these tests out this way, and passes
  no `-skip` ([below](#why-the-race-step-passes-go-test-no-skip-pattern)).

Rebalance with `.github/scripts/go_legs_groups.py <module> <package> <groups> <parallel> <list>
<source> <run>...`: it weighs each test by its measured time, or its time over the package's own
`-parallel` where it runs beside others, and deals the tests longest first into the groups. It
reads a `go test -json` stream, or the verbose lines of one where a wrapper printed them. A test's
measured time is its own `Elapsed`, or its longest subtest's where that is longer: Go stops a
test's clock when its function returns, before the parallel subtests it started run, so a test
whose work is in parallel subtests reads close to 0 s by its own clock while it holds its leg for
as long as they take.

Each race leg records a `go test -json` stream through gotestsum and uploads it in its `go-test-events-<job id>` artifact.
Use those streams from a measured run of the head to rebalance the groups.
The generated file's header records the source run.
Rebalance when a leg's log shows the groups have drifted apart, and when
the warnings above name tests the placement rule put somewhere arbitrary.

## Why the race step passes go test no skip pattern

The race legs used to run `go test` with the group's `-run=^(<name>|…)$`, 689 to 865 names and
39.8 to 48.8 KB, and `-skip '^(<the three plugin-pack tests>)$'` beside it.
Go's testing package
asks each test and subtest name of the `-run` pattern and then of the `-skip` pattern
(`testing/match.go`, `fullName`), under its process-wide `matchMutex`, and
`testing/internal/testdeps`' `MatchString` keeps one compiled pattern, which it compiles again
whenever it is asked a different one.
With both patterns, every name compiled the group's `-run`
again, and a `t.Run` in one slot waited for another slot's compile.
In
[run 47610921237](https://github.com/cybermonklabs/legion/actions/runs/47610921237) (head
9557a4e8), groups 1, 2 and 3 spent 32.6, 41.5 and 40.6 s between top-level tests while no test
ran, and a median 83, 106 and 84 ms between one sequential subtest and the next.
On a two-core
machine, group 1's pattern with `-test.skip .`, under which only the matcher runs, took 69.1 s
of the race binary, and `-test.list` of the same pattern, one compile, 4.2 s.
That was 53 to 63 s
of each group's wall (dispatch://INFRA-7828).

So the step passes no `-skip`, and the three tests are in no group instead (the rule above): the
matcher then compiles the `-run` once.
The plain step keeps its `-skip`, the supervise table's
two pins and the session client's left-setting test: it passes no `-run`, so that `-skip` is the
one pattern the matcher asks, and it stays compiled.

## Why the race legs warm the build of the Dispatch and listener commands

In [run 47679934558](https://github.com/cybermonklabs/legion/actions/runs/47679934558),
the first test that needed a Dispatch or listener process built the command through
`packages/daemon/internal/testbuild/testbuild.go#buildEnvoy` while other tests needing that same command waited.
Race legs 1–4 spent 38.5/38.3/40.5/40.8 s building Dispatch and 5.9/9.5/5.8/8.9 s building the listener.
The `internal/daemon` tests need both commands in legs 1–3, and `internal/intake` needs them in leg 4.

Each race leg starts the two builds just after restoring the module and Go build cache.
They run in the background, Dispatch then listener, to overlap later setup and the race step's compile.
The flags, tags and environment must equal `testbuild.buildEnvoy`'s:
`go build -C packages/envoy -o <dir>/dispatch ./cmd/dispatch`, then the same command for `./cmd/listener`.
There is no `-race`, no `-tags` and no environment override beyond the job's own.
Different build settings would use different cache keys and save nothing.
The tests still build and link their own binaries.
No step or test reads the warm builds' binaries under `$RUNNER_TEMP`.
Only Go's normal build cache is shared.

The warm step never waits for the builds, and a failed build leaves the tests to build as before.
The report after the race step never waits either.
It prints each build's exit status, elapsed whole seconds and UTC finish time, or says the build had not finished or never started.
Each status file is renamed into place after the build ends, so the report cannot read a partly written result.
Compare those finish times with the `Time` of each `testbuild: built ./cmd/<command>` output event in `daemon-race.jsonl`.
That file is in the leg's `go-test-events-<job id>` artifact.
The `standard-quiet` formatter does not print passing tests' build lines in the step log.
Both steps have a one-minute timeout and may not fail the job.
The build time stays inside the same job and counts toward its measured time.
A shorter test span alone does not prove a faster job.
