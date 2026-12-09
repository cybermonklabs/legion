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
  rule 4 holds every `-test.skip` name to another target's `-test.run` in the same package.
  Rule 5 holds the daemon groups disjoint, excludes `PLUGIN_PACK` from every group, and checks
  that each part runs exactly its group and `daemon_test` skips exactly the earlier groups and
  `PLUGIN_PACK`, using only one run or skip pattern per target.
  These checks cover target configuration, not whether a test's body can run beside another.
  Each group's regex stays below Linux's 131,072-byte argument cap.
- **A group's `-test.run` is anchored**, `^(Name|Name|…)$`, so a test whose name begins with
  another's runs in its own target only, and each test's subtests run with it.

To rebalance, move test names between groups in `packages/daemon/internal/daemon/test_groups.bzl` based on each target's measured test times.
The `bazel-bep-daemon-go-race-daemon-<leg>` artifacts hold each target's `test.xml` and `test.log` (each Go test runs with `-test.v=test2json` under `--config=ci`).
The current lists carry membership, not new measurements or a promise that the shares take equal time.

## Why the race legs warm the build of the Dispatch and listener commands

The daemon and intake tests start the real Dispatch and listener through `packages/daemon/internal/testbuild/testbuild.go`'s `EnvoyBinary`.
That helper builds each command once per test process, and tests needing the same command wait for its build.
Bazel supplies the command sources, not a prebuilt executable: the tests still build and link their own binaries with the host Go.

Each `daemon-go-race-legs` share starts a background warm build for internal/daemon.
`daemon-go-race-rest` starts it for internal/intake only when its `race` unit runs, never for a merge-order-only run.
The builds run Dispatch then listener, before the race test step, using the restored host-Go cache.
Their commands mirror `testbuild.buildEnvoy`: `go build -C packages/envoy -o <dir>/dispatch ./cmd/dispatch`, then the same for `./cmd/listener`.
There is no `-race`, no `-tags` and no build-specific environment override.
The host Go, workspace, proxy, module cache and build cache are the tests' own: setup-go selects Go, go-daemon restores `~/go/pkg/mod` and `~/.cache/go-build`, and setup-bazel exports that Go's `GOCACHE`, `GOMODCACHE` and `GOROOT` for the tests.
The warm build uses those same paths, whether resolved by Go before that export or inherited after it.
Different build settings or cache paths would not warm the tests' build.
Only Go's normal build cache is shared; no test reads the warm executables under `$RUNNER_TEMP`.
`daemon-go_steps` declares `//packages/envoy:go_tree`, including both commands' Go sources, imports and embeds, and `//:go_work` for the workspace and module files.

The launch step does not wait for the builds, and a failed build leaves the tests to build as before.
The report after the race step does not wait either.
It prints each build's exit status, elapsed whole seconds and UTC finish time, or says that the build has not finished or did not start.
Each status file is renamed into place after the build ends, so the report cannot read a partial result.
Both steps have a one-minute timeout and `continue-on-error`; both bounds count inside the job's duration.
The job limits remain 75 and 45 minutes because their documented sums, including those bounds, remain below the limits.
Neither a cache hit nor a faster job is promised without measuring the resolved targets.
A shorter test span alone does not prove a faster job.

## Reading the daemon jobs' evidence

All four `bazel-test` calls (`legs`, `race-daemon`, `race` and `merge-order`) pass `.github/scripts/go-cpu-exec.py`.
The wrapper writes each Go test binary's wall seconds and its own and waited-for descendants' user and system CPU seconds under `cpu/`.
The wrapper does not record a non-Go test target.
Each of the three jobs uploads that directory and the per-target `*.jsonl` events as `go-test-events-<job id>`, including after failure, using `.github/actions/go-test-events-upload`.
Here `<job id>` is the check-run id in the job URL.
See `docs/testing/which-tests-a-ci-job-ran.md` for downloading and reading those events.

The `cpu/` rows measure whole test binaries, not an individual test or the job's setup and Bazel compilation.
For group targets in the same package, the artifact and Bazel target identify the share: their CPU rows use the same package directory and binary name.
Read `testbuild: built ./cmd/<command> in <duration>` output events for the tests' own command-build durations, and the warm report for whether its build finished and how long it took.
The JSONL events are converted from `test.log` after execution; their conversion timestamps do not date the original build output.
Compare complete job durations, not just those test-build durations, when assessing the warm build.

Keep the other artifacts with the events.
`bazel-reached` records each unit and leg's selected target list, including a `whole` marker where the unit ran whole.
`bazel-bep-daemon-go-<unit>-<leg>` holds the BEP file, actual target list and each target's `test.xml`, `test.log` and outputs.
These distinguish the tests a change selected from the tests that actually ran, and show target failures and compilation time alongside the CPU record.
The rest job has separate `race` and `merge-order` BEP artifacts but one events upload.
