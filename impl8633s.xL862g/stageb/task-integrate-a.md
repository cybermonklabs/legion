# Integration A: FCore's visibility fix and ResolverRest's line through 28df2327, onto stage-b

## Workspace and rules

- Make a git worktree: `git -C /legion/scratch/tmp/gw-stageb worktree add --detach /legion/scratch/tmp/ws-int 5043396cb2`
  (stage-b's head: 34cfab6f, the deposed-contender test fix, plus 5043396c, the move-back endpoint).
  Work and commit only there, with git. Do not push: send each commit id in a progress note; the parent pushes.
- Bring FCore's head in: `git -C /legion/scratch/tmp/ws-int fetch /legion/scratch/tmp/ws-fcore 3b28bea48a0b8f092e174a97e3e2caff716d5f5d`.
  FCore's line is 28df2327 (ResolverRest's contract-only commit) plus five wip commits (218361fc, db080b1b,
  a7d808c9, fc7296df, 3b28bea4). 28df2327 carries ResolverRest's rebuild-boundary work back to 0a5f5b55.
- Read first: `packages/envoy/AGENTS.md`, `packages/contracts/AGENTS.md`, `docs/testing.md`,
  `docs/testing/a-go-test-that-opens-a-nats-client.md`, and in the spec
  (`/legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v101.md`) R1-R6 where your conflicts touch them.
- The pod has 2 CPUs and shared memory. One go command at a time, under
  `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`, `GOMAXPROCS=2`. In the pod run only vet,
  gofmt, `go build` of a changed package and single named tests. Whole packages, controls and the replay go to
  builds Jobs (`"$LEGION_REMOTE_TEST" --help`; `/legion/scratch/tmp/impl8633s.xL862g/rread/launch.sh` shows how
  the parent stages a runner and a diff against a pushed `--ref`; the newest pushed stage-b commit is the ref,
  and your diff is from it). At most one Job of yours at a time.
- Comments say why, only where the code cannot show it. A comment never restates the code, narrates the
  change, records history or an incident, quotes a Dispatch issue or leaves a TODO.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running.
  Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep`
  around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## The change

1. **Merge** 3b28bea4 into 5043396c as one merge commit, message
   `chore(envoy): merge FCore's visibility fix and the rebuild boundary through 28df2327 into fan-out's stage-b line`.
   Keep both sides' behaviour. Known conflicts from a dry run of the same lines: `store/recovery.go`,
   `listenerwire/fanout_generated.go`, `listenerwire/fanout_live_test.go`,
   `listenerwire/testdata/fanout/FanoutAuthorityState.json`. Stage-b's side holds Fix 2 (afdc3e2f: a nonce key
   settles with the source that owns its write; `Recovery.held`/`owning`, `CopyWriter.rebuildOwning`), the
   visibility floor (8c00512b), the replica-loss and pending-test fixes and the move-back endpoint.
   ResolverRest's side holds the open-rebuild record, its progress, the landing wait and the boundary.
   - The contract is `packages/contracts/src/envoy-fanout.ts`. Merge it, then regenerate the Go with the
     contracts package's `gen:go` script and never hand-edit the generated file. If `bun` lacks the contracts
     package's dependencies, install them under `$TMPDIR` as FCore did (its report: a scratch install of zod
     and uuid linked for the run, removed after). Rerun the vectors and size tests
     (`bun test src/envoy-fanout.test.ts`; listenerwire's size and vector tests) and update each stated
     maximum to the measured one.
2. **Controls.** Every patch under `packages/envoy/internal/fanout/controls/` must still apply
   (`git apply --check` at the merge). Regenerate the diff part of each one that no longer applies, keeping its
   header and its fault.
3. **The classification-row test.** `TestEverySubjectFamilyHasAClassificationRow` (protocol package) fails
   for `notifications.envoy.github_rate.>` and `envoy.private.direct_send.>`. Read the test at the merge first.
   Each family needs the row the spec's eligibility rule gives it (spec v101, R2 and its Design section; find
   where each family is defined in `internal/contracts` or `internal/bus` and what it carries). Cite the
   spec's sentence for each row in your report. If the spec gives a family no rule, report that and add no row.
4. **The scan-arm replay.** `TestTheScanArmAgreesWithTheDeliveryPromiseModel` (replay package) failed on
   FCore's line: with FCore's change, a nil `positions` reader at `store/readers.go:776`, through
   `scan.Partition.commitProgress` ← `StoreBoundary` ← `Rebuilding.Step`, on `restartRestoreTopicKeptRow`; at
   28df2327 alone, 'the arm's state differs from the model's' and 'the restore boundary waits…'. Stage-b
   carries the model that rebuilds through Through (d8cd903f), which 28df2327's code was written against, so
   run the replay at the merge first. Run it in a builds Job with the model tools installed as
   `/legion/scratch/tmp/fcore-remote-replay-control.sh` does. Fix each remaining failure at its cause; a nil
   reader is a wiring fault, never a nil check that hides it. Say for each failure whether the code or the
   replay's harness was wrong.
5. **Proof at the merge**, in builds Jobs: the whole natslive selection of `internal/fanout/...` (protocol,
   store, scan, router, service, replay, fenceproof, fanouttest), `listenerwire`, `cmd/fanout` and
   `cmd/fanoutproto`, then every control whose test the merge can reach, each by the command in its header,
   each failing. Vet (`-tags natslive`) and gofmt on every changed package.

## Report

The merge commit and every later commit id, each conflict and how you resolved it, each regenerated control,
each Job's log path and package results, each control's outcome, the measured maxima, and the
classification rows with their spec sentences.
