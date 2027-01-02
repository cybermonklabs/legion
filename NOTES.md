# Notes of INFRA-10507 implementer-10 (scratch, not for merge)

## State on 2 January 2027, 12:40Z
- #21551, branch `legion/INFRA-10507.sources-components`, head `1fbad249024749ad075fe91aec50e690400b1666`, approved by reviewer-10 and accepted by the architect. `c-values-kept` has a pass at this head.
- The join with the train's group `g0102-5b` (`eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882`): `58c98b0e1de4813d6634cc5f473fce17275a0f2c` (`mg13/join2`, entries included; `mg13/join` without them), on `scratch/infra-10507-sources-components-n27`. Made by `mg13/carry2.sh`, `mg13/solve3.py`, `mg13/fix743.sh`.
- Both vets and 7 more targets passed there: run `20270102T120849Z-58c98b0e1de4-297e`. Then, in one job: `n26/a-gen.sh` (generators) and `n26/b-labels.sh` (150 targets in `n26/labels`).
- For the train, joined with #22458's `2ebd1003528025ff0a32b25f8afb87c87ba690f2`: `bf2fa9e99bd0e255617442341466bc4616d862b9` (`mg14/join`), on `...-n28`. By hand only `migrations_written_once_test.go`. No run of its own.
- #22772 clashes with #21551 in six files under `api/`; the architect took it out of this group.
- 13:35Z: of the group only #22375 and #22728 must be on `main` before my merge (`mg15/real.sh`, `mg15/members`); #17201, #23076 and #22848 clash only in short lists. The one red client test was a Bazel-only test run with plain `bun test`, also red without #21551 (run `20270102T130646Z-58c98b0e1de4-bb38`).
- Then: merge `main` into #21551 with the same solution and nothing else, entries as a second commit, push once, tell reviewer-10 and the architect. Name `store/repository_naming.go` and migration `20261229080704` in the description as readers of `spec_sources`.
- #23354 is closed: `main` has a better repair in #23300 (`881933cfab`).
- The launch lock is over (architect, 12:39Z). Every launch has `LEGION_REMOTE_TEST_SRC_BUNDLE=off`, one launch at a time, none below 2 GiB of `MemAvailable`. If the guard kills the launcher's helpers, follow the pod: `kubectl --context theorem-us-central1 -n builds logs -f <pod>`.

## Older notes, for the head `7359e4be59ae`

- Pull request #21551, branch `legion/INFRA-10507.sources-components`, head `7359e4be59ae97e7d09f454a14551596194feff7` (merge of `cce2847ebe6d` with `main` `06232b21f0fa`).
- Later deletions: `scratch/INFRA-10507-w2-sources` at `262965ecd56d71712763eb37f0503b73cfb3441a`. The same change passed on the cluster as run `20270102T040827Z-5a8c024cfe00-a5d7`.
- Runs at the head (logs: `gs://theorem-build-io/out/legion/<run>/pod.log`):
  - generators, type checks, vets: `20270102T045100Z-7359e4be59ae-06af`
  - Gazelle and `go_vet_linux`, passed: `20270102T045743Z-7359e4be59ae-9f4e`
  - two-build run beside v102.3.0 and v102.0.0: `20270102T050339Z-7359e4be59ae-f015`
  - negative control, failed as it must: `20270102T052237Z-0931c6f68200-c37d`, commit `0931c6f682008cc01a4d040de477a2574f3e86c9`
  - all other sets in one call, labels in `labels-all.txt`: `20270102T054427Z-7359e4be59ae-5ba4` (123 targets; the call before it, `20270102T053107Z-7359e4be59ae-b8c4`, named targets that no longer exist and tested nothing)
- Result of that large run: 310 of 311 tests passed. `dispatch_multiprocess_test` shard 12 failed (`TestAWorkerAloneDoesTheWorkOfEachLoop`), by a seed of this change: `worker_alone_documents_multiprocess_test.go:366` lacks `answered_at`, so `markStale` marks `acme/display-tree` for a read. The fix is commit `c2f3ef3b522ce87a4424b6dbc06285c647019a4c` on `scratch/infra-10507-sources-components-n18` (one file, one column), not yet on the pull request's branch. `n18/run.sh` tests it on the cluster.
- `race/components-race.py <dsn of a database named sc_race> 6 <built | no-mirror | no-drop>` races the imports and source removals of both builds on the migration's own triggers. Results in `race/result2.txt`. A source that comes back must get a new id there, as in the product: with its old id an import that waited can write without a lock.
- One launcher call at a time, and all labels in one call: each call takes about ten minutes here before its Job exists.
- `LEGION_REMOTE_TEST_SRC_BUNDLE=off` lets the Job fetch the pushed commit itself.
- These paths expect the directory `/legion/scratch/tmp/sc`.

**State at 10:32Z on 2 January 2027:** `1fbad249024749ad075fe91aec50e690400b1666` (`head24`) is the head of #21551, pushed at 10:28Z, and the description is published (`body24-now.md`). tester-10, reviewer-10 and the architect know the head and what differs from `0c94ccfd6352`. Runs: `20270102T093242Z-9f09d47a2d30-5507` (300 of 301, a time cap of a test of main), `20270102T101214Z-1fbad2490247-1c63` (52 of 52 store tests).

**Since then:** the two-build test passed at the head (`20270102T102552Z-1fbad2490247-b118`), recorded for `c-values-kept` (`b005ed56-bb5a-42ae-a1d1-f5fa2f1b64f5`).

**Join with the train's group g0102-5** (architect's comment `90888498-3bc2-487d-bd6a-b6ad5e24059b`): `2049b97c8ed56cf31ab2abab69bb123013557471` on `scratch/infra-10507-sources-components-n26`, parents `head24` and `fd4236351981`; `mg12/solve.py` and `mg12/solve2.py` made it. All three roles have it. When the group is on `main`: merge `main` (never the train's ref) into the pull request with the same solution and nothing else, then compare the tree of our files with the join's, and name each file that differs.

**11:12Z: g0102-5 never lands; g0102-5b replaces it** (architect's comment above, edited; landing 12:45Z to 13:30Z). `mg13/watch.sh` waits for the ref and runs `mg13/carry.sh`: new join in `mg13/join`, with the three changelog entries in `mg13/join2`, pushed to `scratch/infra-10507-sources-components-n27`. Then run `n26/gen.sh` and `n26/labels` at `mg13/join2` (not at the old join). For the real merge: merge of `main` with the join's solution only, then the entries as a commit of their own if they are still unreleased.

**Slow store test:** #23354 (draft, `slow/head`, INFRA-10598's commit `b934759236` alone). Control `slow/ctl` on `scratch/infra-10507-slow-store-test-control`. Body: `slow/body.md` has `@@PROVEN@@` and `@@NOTPROVEN@@`. Mark it ready when both runs are in, then tell the architect, who names a reviewer.

**Runs:** `n24/after.sh` (control x24 of the payload test), then `n26/run2.sh`: generators (`n26/gen.txt`), `slow/head.txt`, labels (`n26/out.txt`), `slow/ctl.txt`.

**Left:**
1. Control x24 must fail on `source`. Then fill `@@TWO@@`, `@@CONTROL@@`, `@@NOTPROVEN@@` in `body24.md`, publish, and tell tester-10, reviewer-10 and the architect.
2. reviewer-10 runs `requests_test` at the head: put their run id in the description.
3. `ci` at the head, once, when it settles.
4. Delete the scratch branches when the tester needs none. `-n17` is the negative control of `c-values-kept`, `-n23` the control of the payload test.
