import Cores.Workflow.OwnPullChange

/-!
# LateOwnMergeDropped: without the fix, a late own merge opens no check where a linked merge counts

The run's merges counted the issue's own merged row only where GitHub made its merge in the run
(`madeInRun`). A late own merge of a task at its merge — merged as its task's own, its `merged_at`
before the run's start — was taken, yet dropped from the run's merges, so where a linked pull request
merged in the run that linked check opened and the own merge's did not.

This plants that count (`runMergesOld`) and refutes `OwnPullChange.own_merge_counted`, with a control.
-/

namespace Workflow.Faults.LateOwnMergeDropped

open Workflow.OwnPullChange

/-- The count before the fix: the own row only where GitHub made its merge in the run. -/
def runMergesOld (own : MergeRow) (set : List MergeRow) : List MergeRow :=
  (if own.inRun then [own] else []) ++ set.filter (·.inRun)

/-- `#43`, the own pull request merged as its task's own an hour before the run: by the old count, in
no run merge. -/
def ownLate : MergeRow := { repo := "sjawhar/legion", number := 43, mergedAsOwn := true, inRun := false }

/-- `acme/deploy#7000`, a linked pull request merged in the run. -/
def linked : MergeRow := { repo := "acme/deploy", number := 7000, mergedAsOwn := false, inRun := true }

/-- The old count drops the own merge where the linked merge counts: only the linked merge opens a
check. -/
theorem old_drops_own : runMergesOld ownLate [linked] = [linked] := by decide +kernel

/-- The fix opens both. -/
theorem fix_opens_both : runMerges ownLate [linked] = [ownLate, linked] := by decide +kernel

/-- Control: the same own merge made in the run is counted by the old rule too. -/
theorem control_own_in_run :
    runMergesOld { ownLate with inRun := true } [linked] = [{ ownLate with inRun := true }, linked] := by
  decide +kernel

/-- **The old count refutes `OwnMergeCounted`**: the own merge, merged as its task's own, is in no run
merge. -/
theorem refutes : ¬ OwnMergeCounted runMergesOld := by
  intro h
  have hm := h ownLate [linked] rfl
  rw [old_drops_own] at hm
  exact absurd hm (by decide +kernel)

/-- info: 'Workflow.Faults.LateOwnMergeDropped.old_drops_own' does not depend on any axioms -/
#guard_msgs in #print axioms old_drops_own
/-- info: 'Workflow.Faults.LateOwnMergeDropped.fix_opens_both' does not depend on any axioms -/
#guard_msgs in #print axioms fix_opens_both
/-- info: 'Workflow.Faults.LateOwnMergeDropped.control_own_in_run' does not depend on any axioms -/
#guard_msgs in #print axioms control_own_in_run
/-- info: 'Workflow.Faults.LateOwnMergeDropped.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LateOwnMergeDropped
