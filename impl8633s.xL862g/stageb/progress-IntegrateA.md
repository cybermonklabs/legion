# IntegrateA progress (INFRA-8633 integration A)

Workspace: /legion/scratch/tmp/ws-int (git worktree of /legion/scratch/tmp/gw-stageb). Nothing pushed.
Pushed ref for Jobs: 5043396cb262312ef63c16edb6d96418e61641e3 (refs/heads/legion/INFRA-8633.stage-b).
Scratch: /legion/scratch/tmp/tmp.ND3vA4pl05 (launch2.sh: Job at base + diff to a commit; launch3.sh: diff to the working tree;
runners replay-run.sh, replay-dbg-run.sh, suite-run.sh, controls-run.sh; ctl-list.txt / ctl-a.txt / ctl-b.txt: 133 controls of
resolved files plus the 18 regenerated; ctl/ is a worktree at 0945d7c9 used to regenerate controls, regen.sh, vetctl.sh).

## Commits (in order)
- 0945d7c9b474dacd96cf874fc87d3eb29b6fda5c merge (parents 5043396c, 3b28bea4), option (a) for the hold kinds.
- a3d05e05cbadc5ae4371c944b7f311729dcb874b controls: all 477 apply; 17 regenerated + omitted-source-decided.
- 9a011f10e67f00ebf71c06f1bae99f97ac97fbd8 fix: StoreBoundary before Start stores the boundary via StoreOpenRebuild (no commit).
- bf957579c3ccff1302544d162c4fd864e373b98b harness: retry a rebuild step answering ErrUndecided (decidedRebuildStep).
- db9c4dd079a5b361663d88732f8b5192c1fabbb1 harness: lateMarker counts the model's rebuildStep.
- 8c498d3eda91d859052d62d52e7935d91a89861c fix: boundary read runs under the rebuild's own context (Rebuilding.ctx/end).
- 335d2e6e9aac941828afd2758a4931c771e63eee model (a): rebuild commits as the code does; rebuildProgressStored; fault
  rebuild-commit-past-unstored-write on the 19 restore rows; faults + control re-anchored (IntegrateFinish).
  Local checks (pinned quint 0.35.0 at /legion/scratch/tmp/modelrebuild-tools): typecheck ok; all 30 scenario
  tests pass; the control fails its 4 runs; the new fault is caught in restartRestoreTopicKeptRow by simulation.
- f43864dce35cbcfd1ccf5f4a67d3d02958523ff8 harness draft: rebuildCommit row, forced restart starts at activation,
  commit after the rebuild's last step (DBG dump removed; saved at intfin.LYaB33/dbg-dump.go.txt).
- 312b9ecc43522766ed74dcc9978a40267b564a2e controls context-left-out, holds-copies-on-landing regenerated (8c498d3e
  had broken them).
- e097be82b10fc30a5316eb6b7c8b8283ca1ab065 fix (b): core owes the registration marker again for a re-decided record
  of the registration in force (route.go applyContext `again`); test
  TestARebuildStoresAgainTheMarkerOfARegistrationItsRecoveredStateHolds (store) passes in pod; control
  redecided-registration-unmarked fails it in pod; drop-registration-marker, marker-on-lost-head,
  new-pair-marker-ignored regenerated (new-pair-marker-ignored now compiles: `moved && false`). All 478 controls
  apply. Open point for Main: the registration marker id names ENVOY_NOTIFICATIONS' identity, so after a restore
  that also gives ENVOY_NOTIFICATIONS a new identity a kept marker gains a second (new-id) marker.
- 2226bbbd17db55d08733f0fcf3af72e2881aef99 fix (c): StartRebuild stores the replaced-identity stream_replaced at the
  start only in registered contexts; owes it to other head-holding contexts (CopyWriter.replaced), stored right
  after the first registration marker the rebuild stores there (storeOwned -> storeReplaced), leftovers before
  rebuild_complete (Step); Recovery.replaced kept past stored progress (keep). Test
  TestAContextAppliedOnlyInTheRebuildGetsStreamReplacedAfterItsRegistrationMarker passes in pod; control
  replaced-at-rebuild-start fails it in pod (header names only the store test so far; add the replay row once a Job
  shows which row it fails). Changelog INFRA-8633-fanout-late-stream-replaced-Changed-20261225-090000.yaml.

IntegrateFinish scratch: /legion/scratch/tmp/intfin.LYaB33 (launch-model.sh + model-run.sh = the model Job; regen.sh
prep/finish regenerates a control's diff keeping its header; dbg-dump.go.txt is the removed DBG block).
- model1 (335d2e6e): model Job running as bg job of IntegrateFinish; log will be intfin.LYaB33/model1.log, summary
  model1.out (PASS/FAIL lines; the extras' faults from modelrebuild-remote.sh are EXPECTED to escape).
- Progress notes sent to Main: commit mapping of commitStep (explicit CommitStep call, no wait for stored checkpoint).

## Job logs
- replay1.log (a3d05e05): scan arm panic, nil positions (activation rebuild stepped before Start).
- replay2.log (db9c4dd0): scan 17 rows / router 14 rows fail; classes (a)-(e).
- suite1: cancelled (stale head), no result.
- dbg1.log (8c498d3e + uncommitted debug dump): focused rows with DBG state dumps.
- Item 2: classification test passed in pod at a3d05e05 (rows exist from 3c18bc97).

## Decisions from Main
- (a) code right; change the model so its rebuild commits as the code does (own commit; README; faults re-anchored; new
  fault committing past an unstored write; models validate + TestEachOutcomeTraceDecodes + delivery-promise rows at ci
  depth in a builds Job like /legion/scratch/tmp/modelrebuild-remote.sh).
- (b) code wrong: a rebuild must store again the registration marker of a registration it re-decides that the recovered
  state already holds (spec line 176). Fix + test + control.
- (c) DECIDED (architect): code moves to the model's timing. A context whose registration the recovered state already
  holds keeps stream_replaced at the rebuild's start (part (5) as today); a context whose registration committed before the
  restore but was not applied at recovery gets it when the rebuild applies that registration, at the place relative to the
  registration marker where the model's lateReplacedMarker puts it. Control: storing it at the rebuild's start for every
  context must fail the replay row.
- (b) test must show: a kept marker dedups under the same copy id, and a lost one is stored exactly once.
- Architect confirms (a), (b), (d), (e) and 8c498d3e. When all five are in, send Main the model commit id and the replay
  Job's result.
- (d) harness wrong: ack shortfall over sources only a rebuild decided must be excused.
- (e) harness: arm reads Through later (landing poll on fake clock); make the arm read its boundary within the restore step.

## Uncommitted in ws-int now
- nothing.

## Remaining (IntegrateFinish stopped here at its request budget)
1. Regenerate over 2226bbbd the two controls that no longer apply: context-left-out (store/recovery.go: Rebuilding
   field `registered`, `r.registered = registered` after registeredMailboxes, rebuild_complete loop over r.registered)
   and restore-marks-applied-only (fault: stream_replaced only in applied contexts -> e.g. skip the headMailboxes read so
   `owed` stays nil). Use intfin.LYaB33/regen.sh; vet each with the control applied.
2. Pre-existing failure (also at e097be82, before any (c) change): TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord
   fails because store.CopyWriter.Rebuild returns the first ErrUndecided step (boundary read beside the steps has not
   finished when Step reaches the tail). Planned fix, its own commit: in Rebuild, on errors.Is(err, ErrUndecided), sleep
   headLandingPoll on w.owner.clock and step again (owner stop errors still end it). Other Rebuild-based store tests may
   be racy for the same reason.
3. (d) and (e) harness fixes (not started).
4. Read model1's result; fix the model if a row fails; update README Bounds (state counts/timings) from model1.out.
5. Replay Job (tmp.ND3vA4pl05/launch2.sh replay-run.sh <name> <commit>) until both arms are clean; then progress note to
   Main with model commit 335d2e6e and the replay result; run the (c) control against the replay rows and add the row's
   command to its header.
6. Suite Job at the final head, then control Jobs ctl-a.txt, ctl-b.txt, plus a list with redecided-registration-unmarked,
   replaced-at-rebuild-start, drop-registration-marker, marker-on-lost-head, new-pair-marker-ignored and the other
   route.go/recovery.go controls; one Job at a time. Then vet and gofmt.
Hold-kind meeting points for the later (b)-of-holds commit: partition.go decide (Resolve failure -> p.held vs head-read
failure -> holdHead), hold.go holdHead fallback p.held, decideHeldHead/resolveHead/drainDecide/rederiveContext (no Resolve).
