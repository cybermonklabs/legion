# HoldWork: the session hold for an unresolvable head, then f-resolver part (8)

## Workspace and rules

- Make a git worktree from IntegrateA's newest commit (ask the parent for its id if this brief names none):
  `git -C /legion/scratch/tmp/gw-stageb worktree add --detach /legion/scratch/tmp/ws-holdwork <commit>`.
  Commit there with git, conventional messages, only your own paths. Do not push; send each commit id in a
  progress note. When the parent tells you IntegrateA's final head, rebase your commits onto it.
- Read first: `packages/envoy/AGENTS.md`, `docs/testing.md`, `docs/testing/a-go-test-that-opens-a-nats-client.md`,
  spec `/legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v101.md` (the session hold, R7's `fanoutread`), and the
  plan's `f-resolver` block in `/legion/scratch/tmp/impl8633s.xL862g/stageb/plan-now2.md`, item (8) whole.
- The pod has 2 CPUs and shared memory. One go command at a time, under
  `flock -w 1200 /legion/scratch/tmp/impl8633s.xL862g/build.lock`, `GOMAXPROCS=2`. In the pod run only vet, gofmt,
  builds and single named tests. Packages and controls go to builds Jobs; `/legion/scratch/tmp/rs-remote.sh`
  shows a launcher that stages a diff against a pushed ref (set `BASE` to the newest pushed stage-b commit and
  pass your worktree's diff with `DIFF=`). One Job at a time.
- Tests are written first and must fail before the change. Each control is a patch under
  `packages/envoy/internal/fanout/controls/` with a header that names its test and the command, and fails it.
- Comments say why, only where the code cannot show it. A comment never restates the code, narrates the
  change, records history or an incident, quotes a Dispatch issue or leaves a TODO.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running.
  Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep`
  around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## Commit 1: an unresolvable head holds its session, not the partition (the architect's decision)

Today two hold kinds meet (IntegrateA's list):
- `scan/partition.go` `decide`: a failed head read on an own-session head starts a session hold (`holdHead`);
  a failed or `unavailable` `Resolve` holds the whole partition (`p.held`).
- `scan/hold.go` `holdHead`: falls back to `p.held` when `UnresolvedValue` fails.
- `scan/hold.go` `decideHeldHead` (head read only), `resolveHead` (head read plus confirmation), `drainDecide`
  (head read plus confirmation) and `rederiveContext` (`resolveHead` plus head read) never call `Resolve`, so a
  drained or re-derived registration takes the head's own sequence as its cut, not the resolver's pair.

The change:
- A `Resolve` failure or an `unavailable` answer on an own-partition head becomes a session hold with cause
  `unavailable`; the partition goes on with every other session.
- The hold's resolve check, the drain and the rederive call `Resolve`, so a drained registration takes the
  resolved pair, not its own sequence.
- The hold ends when `Resolve` answers, or by the hold's other ends.
- Delete the partition-wide `p.held` path for a resolver failure. A `ConfirmRegistration` error keeps the
  partition-wide hold (a confirmation is not a head the resolver cannot resolve).
Test (natslive, written first): one session's head is unresolvable; that session holds, another session on the
same partition copies on time, and once `Resolve` answers the held session drains with the resolved pair.
Controls: a build that holds the partition; a drain that takes the registration's own sequence.

## Commit 2: f-resolver part (8), the lowest held source in the checkpoint

Build item (8) of the plan's `f-resolver` block exactly as it states: the optional pair
(`lowest_held_stream_id`, `lowest_held_seq`) written in the checkpoint batch from the partition's held contexts
and omitted when no hold stands; every batch that ends a hold rewrites it (released copies, a replacing
registration, `context_unknown` markers); `fanoutread.CopiedThrough` answers not yet while a pair names a source
at or below `seq` or another identity, and prints each pair; the size test measured again with the pair at its
longest (report the new `FanoutCheckpointMaxBytes`); the two named tests and their controls. Today
`commitProgress` builds each checkpoint without the pair, and only a plant in `store/oldest_owed_live_test.go`
sets it: replace the plant with the real write where that test can use it.

## Proof

In builds Jobs: each new test, then each new control by its own command, then the whole natslive selection of
the scan, store, service and fanoutread packages. Vet (`-tags natslive`) and gofmt on every changed package.

## Report

Each commit id, each test and control with its command and outcome, each Job's log path, the measured checkpoint
maximum, and every package failure with its first lines.
