# WarmStart: each deciding run's phase starts fan-out warm, from a snapshot of its population

## Why

The deciding benchmark (`packages/envoy/loadtest/envoyload`, native runs under `runs/native/`) measures fan-out's
prototypes under a profile's load. A native step starts its sessions before its clock. A 101,080-session step
writes about 910,000 registration sources at once (3 contexts × about 3 head revisions per session), and one scan
partition takes them at about 70 a second: about 3.3 hours of catch-up. Control run
`session-start-p1-261225-064800-b602` (results under
`gs://theorem-build-io/results/infra-8633/envoy-harness/session-start-p1-261225-064800-b602/`) measured this.
Production finds its sessions registered long before, with a churn of 5.4 starts a minute inside the measured
phase. So the architect decided: every phase whose population differs from the phase before starts fan-out warm,
from a snapshot of that population that fan-out has fully taken.

## Workspace and rules

- Workspace: `/legion/scratch/tmp/gw-bench`, a git worktree of `legion/INFRA-8633.benchmark` at 50e002067a
  (pushed). Read `git log --oneline 6a2e1dd2..50e002067a`: SessionStart's commits (start allowance, progress
  watch, 32-way starts, catch-up wait, native allowance, the read-once rule, fail-closed routes). Their tests pass.
  Commit with git, conventional messages, only your own paths. Do not push: send each commit id in a progress
  note and wait for the parent's word that origin has it before you render a run at it.
- Read `packages/envoy/loadtest/envoyload/README.md` (the run file, the native run files, running a run, the
  native driver), `packages/envoy/AGENTS.md`, `docs/testing.md`, and the spec v100/v101's R2 and its "deciding
  run" text: `/legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v101.md` (search "full-store", "R2", "one-times",
  "ten-times").
- The prototypes under test are fixed at the kept commit 1c65ef184c05e63a325161820d31fe97ef47e8ae
  (`fanoutproto`, built by the run file's `commit: benchmark`). Change nothing of them.
- The pod has 2 CPUs and shared memory. One go command at a time, under
  `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`, `GOMAXPROCS=2`, named tests only. The
  package's whole selection runs in a builds Job (`"$LEGION_REMOTE_TEST" --help`). Live runs go through
  `loadgen envoy-job render` and `loadgen envoy-job launch`, as
  `/legion/scratch/tmp/impl8633s.xL862g/deciding/deciding.sh` does.
- Comments say why, only where the code cannot show it. A comment never restates the code, narrates the
  change, records history or an incident, quotes a Dispatch issue or leaves a TODO.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running.
  Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep`
  around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## The architect's conditions (Envoy 2026-12-25 07:05Z and 07:06Z)

1. **Snapshots:** one per arm and partition count, and per population (scale) and seed only where the run's
   session population differs between them. Make the population independent of the seed if the profile allows,
   so one snapshot serves all three seeds. Report the count: 48 if seed-independent (2 arms × 6 partition counts
   × 4 populations: scale 1, scale 10, fanout, topics), 144 if not. Confirm both numbers from the run files.
2. **Building one:** register every session of the population (live and absent, with their contexts and
   follows as the plan gives them), then let fan-out catch up with no deadline, until every checkpoint (on the
   read-once arm, the router's and each partition's routed-through, by the fail-closed rule already built) is at
   the stream's end. Then snapshot every stream and bucket together at one quiet point. The build is setup:
   record its catch-up time and throughput as a diagnostic, never a criterion.
3. **Restoring:** a run restores its snapshot into its fresh cluster before fanoutproto starts. Fan-out must then
   start as after an ordinary restart: no restore detected, no rebuild, no `stream_replaced`, gap or
   `rebuild_complete` marker, and its first post-clock source copied in order. Read how fan-out at 1c65ef18
   detects a restore: each stream's identity (`bus.StreamIDMetadataKey` in the stream's config metadata;
   `store/copy.go` `notificationsIdentity`, `readMailboxIdentity`; `store/lead.go` `readControlIdentity`), the
   recovery records' chain, envoy_fanout's state and epoch. Make sure the restore keeps every identity it reads.
   A run where fan-out detects a restore or writes any such marker fails 'warm start broken'.
4. **Record:** each run, and each phase, names its snapshot and the snapshot's build run.
5. **Phases (form (c)):** a load run keeps its phases in order. Before each phase whose population differs from
   the phase before: stop fanoutproto, restore that phase's population snapshot into the run's cluster, start
   fanoutproto again with the same clean-start check, then start the phase's clock. The full-store phase, at
   one-times load, restores the one-times snapshot after the ten-times phase. Each phase's record names its
   snapshot and the restore's duration. The restore is setup, outside every window.
6. **Check first, before the build:** no v63 criterion and no R2 sentence reads state carried from one phase into
   the next. If one does, stop and report it.
7. **Control runs:** scan and router at p1 from a snapshot, showing the clean start and the phase completing,
   before the deciding run's relaunch.

## Design points to settle and report

- Where snapshots live (`gs://theorem-build-io/...` under the run's results folder or a `snapshots/` folder of
  infra-8633), how a run names one (by content: the population's digest), and how render and launch stage it.
- How to snapshot: JetStream's stream snapshot and restore API keeps a stream's config (with its metadata) and its
  sequences; check that it keeps everything fan-out reads, including KV buckets and the first and last
  sequences, and that the run's NATS servers (nats-server 2.15.4) accept it.
- How a build runs: a run file kind of its own (a `snapshot` executor or a flag), launched as a Job like the others,
  with its own deadline (hours), its progress events, and the watchdog.
- The deadline: the restore time per changed phase joins the start allowance, and the start allowance of a warm
  phase is only its restore and fanoutproto's start.
- What the session_start record becomes for a warm phase.

## Tests

Behaviour tests for: the population digest (same population, same snapshot; a seed that changes registrations
changes it); the clean-start check (a restore marker or a detected restore fails 'warm start broken'); the phase
restore order (stop, restore, start, check, clock); the record's snapshot fields; the render's allowance. Each
with a control that fails it.

## Report

Your reading of condition 6, the snapshot count with its basis, the design, each commit id, each test and control
with its command and outcome, the control runs' ids and numbers (restore time, clean start, phase completion),
and what remains.
