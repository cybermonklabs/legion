# The native driver's session start: fast enough, covered by the deadline, caught up before the clock, watched

## Workspace and rules

- Workspace: `/legion/scratch/tmp/gw-bench`, a git worktree of `legion/INFRA-8633.benchmark` at
  6a2e1dd2d4c12cc3f2e370186683937ec5a1eb2d (pushed). Commit there with git, as `wip(SessionStart): <step>`,
  holding only your own paths. Do not push: send each commit id in a progress note, and the parent pushes.
- Package: `packages/envoy/loadtest/envoyload` (the load harness of the deciding benchmark). Read its
  `README.md` sections "Running a run", "The run file" and "The native run files" before you change it,
  and `packages/envoy/AGENTS.md`, `docs/testing.md`.
- The pod has 2 CPUs and shared memory. Run one go command at a time, under
  `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`, with `GOMAXPROCS=2`, and only the tests you
  name (`-run '^TestX$'`). No whole-package run in the pod: the package's whole selection goes to a builds Job
  (`"$LEGION_REMOTE_TEST" --help`; the parent's launcher `/legion/scratch/tmp/impl8633s.xL862g/rread/launch.sh`
  shows the staging of a runner and a diff).
- Comments say why, only where the code cannot show it. A comment never restates the code, narrates the
  change, records history or an incident, quotes a Dispatch issue or leaves a TODO.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running.
  Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep`
  around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## The defect, with its evidence

The deciding run (468 native runs, `runs/native/`) is paused because no native run reaches a 101,080-session
phase before its attempt's deadline.

- `broad-follow-p1-s20903` (one phase, scale `fanout`): the driver wrote its route probe at 04:19:18, then no
  event for 51 minutes, and at 05:10 cut the workload at the deadline reserve: `status cut_short`,
  `phases []`, fanoutproto's peak CPU 0.01 cores. Result:
  `gs://theorem-build-io/results/infra-8633/envoy-harness/broad-follow-p1-261225-041520-62b6/09c7f1b3-79e1-4f5f-9c3c-62ac7696a199/results.json`.
  Every broad-follow p1 run did the same; one of them still exited 0 at the launcher.
- `load-p1-s20903` (phases one-times, ten-times, full-store): 12.7 minutes with no event before the one-times
  clock (04:19:13 to 04:31:55), then the phase; its ten-times setup began at about 05:12 and its attempt
  deadline is 05:53:29. Folder `results/infra-8633/envoy-harness/load-p1-s20903-261225-041455-b56d/`.
- In the pod, `BuildSchedule` + `nativeSchedule` + `planNative(&s, 1)` for `profiles-measured-2026-12-24.yaml`
  take 0.3 s at scale 1 (10,108 sessions) and 2.4 s at scale fanout (101,080 sessions). So the schedule is not
  the stall.
- Before each step's clock the driver starts every absent session one at a time (`startAbsent`,
  workload_native.go:1404) and then every scheduled session at `StartConcurrency: workloadSessionConcurrency`
  (4) (workload.go:5263, events.go:1247). Each native start is three `Ops.Register` calls and a presence write
  (`NativeSessions.StartSession`, sessions_native.go:662). The observed rate is about 13 sessions a second.
- The attempt's deadline has no allowance for session starts: `eff.Duration = DefaultLoadBuildAllowance (30m) +
  settle + phase lengths` (run.go:1021), and `jobDeadlines` adds only `DeadlineReserve`.

## The change

1. **Start rate.** Start a native step's absent sessions and its scheduled sessions with bounded concurrency,
   high enough that a 101,080-session step and its absent population start in a stated time on the deciding
   run's cluster. Measure the per-start latency and the reachable rate on the real cluster before you choose
   the bound (item 5). Keep every seeded draw and every session's id, spec and contexts as they are. The order
   in which starts complete may change.
2. **Caught up before the clock.** The faster starts write their registrations faster than fan-out may
   process them. Before the schedule's clock starts (the `BeforeClock` point or just before it), wait until
   fan-out has taken every registration that the starts wrote: each partition owner's checkpoint in
   `envoy_fanout` at or past ENVOY_NOTIFICATIONS' last sequence read after the last start ended. Bound the wait.
   Record when it began and ended in the step's results, and fail the step with a clear reason at the bound.
   If the harness already waits for this, cite the code and skip the item.
3. **The deadline covers the starts.** At render, add to the run's duration a start allowance for each step:
   its sessions to start (scheduled plus absent, from the same plan the driver uses) at a stated rate, plus the
   catch-up bound. State the rate and its source (item 5's measurement) in the code beside the constant and in
   the README.
4. **A progress watchdog.** During session starts and the catch-up wait, write a progress event at least once a
   minute: sessions started of the total, and the catch-up's position. A run that writes no event and no
   process sample for a stated bound (10 minutes unless you show a reason for another) ends at once, failed,
   with the reason "no progress for <bound>". It must never end a run that progresses. The launcher must not
   score such a run as a pass.
5. **The live proof.** Add one control run file under `runs/controls/` (or the README's place for such files):
   native, `scan`, one partition, the measured profile, one phase at scale `fanout` with a short ramp and
   duration. Render and launch it once through `loadgen envoy-job render` and `loadgen envoy-job launch` at your
   commit, as `/legion/scratch/tmp/impl8633s.xL862g/deciding/deciding.sh` does (copy its render and launch
   lines; the harness commit must be pushed, so send the parent your commit first and wait for the parent's
   word that it is on origin). The run must start its sessions within the stated allowance, catch up, run its
   phase and end `passed`. Report its start rate, catch-up time and total time from `results.json`.
6. **Tests.** Behaviour tests for: concurrent absent and scheduled starts (bounded, every session started, an
   error stops the rest); the catch-up wait (passes when the checkpoint reaches the sequence, fails at its
   bound); the render's allowance (a 101,080-session step adds its allowance); the watchdog (ends a run with no
   event for the bound, never one with events). Each with a control (a patch that breaks the rule) that fails
   it, named in the test's comment or in your report. Update every existing test that pins the old deadline.
7. **README.** Say what a native step does before its clock, its start rate, the catch-up wait, the allowance
   and the watchdog. One sentence per line where the file uses that form.

## Report

Each commit id, each test and control with its command and outcome, the live run's id, its results path and
numbers, and what your change can alter in a run that already finished (schedule draws, measured window,
results fields). Send progress notes with each commit id.
