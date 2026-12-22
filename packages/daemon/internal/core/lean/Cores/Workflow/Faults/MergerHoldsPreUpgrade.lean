import Cores.Workflow.Witnesses.Round

/-!
# MergerHoldsPreUpgrade: a merger is held by an approval that was never saved

The planted fault of `tellMerger` before c2101c3a's guard (Go `core/workflow/approval.go:151-155` at c2101c3a): a task
already at its merge before the upgrade has no saved approval (it reads no and never reset, `resetWhy` empty). Every
fact at its merge that leaves no rerun owed told its merger to hold, a hold nothing could lift. Since c2101c3a such a
merger is told nothing; one whose approval reset, or with a stale step owed, is still told to hold.

Task `a` of `Witnesses/Round.lean` at its merge (3), its line with a reviewer's step (2), its own pull request
`acme/app#7` open at `h2`, the approval reading no and never reset, no stale step, the merger told nothing yet.

- `QuietBeforeAnyApproval`: that merger is told nothing, and no effect is emitted.
- `fires`: the old `tellMerger` tells it to hold at `h2`. `refutes`: it breaks `QuietBeforeAnyApproval`.
- `control`: the copy meets it; `control_here`: once the approval reset, the copy holds the merger.
-/

namespace Workflow.Faults.MergerHoldsPreUpgrade

open Workflow Workflow.Witnesses.Round

/-- The copy's `tellMerger` without c2101c3a's guard for a merge with no saved approval. -/
def tellMergerOld (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let needsReview := rolePlace t Reviewer != 0
  let merges := t.reruns.isEmpty && (!needsReview || pr.approval.yes)
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words :=
    if merges then
      if needsReview then mergeMayWords pr pr.head
      else s!"No stale step remains for pull request {prName pr.repo pr.number}: merge head {pr.head} only."
    else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

/-- Task `a` at its merge with no saved approval: it reads no and never reset. -/
def legacy : Stepping := stepping (atMerge (approval false))

/-- c2101c3a: a merger whose approval was never saved, with no stale step owed, is told nothing. -/
def QuietBeforeAnyApproval (tell : Stepping → Nat → Stepping) : Prop :=
  (tell legacy 0).s.pullRequest.mergerTold = "" ∧ (tell legacy 0).effects = []

/-- The fault fires: the old `tellMerger` tells the merger to hold at `h2`. -/
theorem fires :
    (tellMergerOld legacy 0).s.pullRequest.mergerTold ≠ "" ∧
      (tellMergerOld legacy 0).s.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-- CLOSED: `QuietBeforeAnyApproval` refuses the old `tellMerger`. -/
theorem refutes : ¬ QuietBeforeAnyApproval tellMergerOld := fun h => fires.1 h.1

/-- The control: the copy meets `QuietBeforeAnyApproval`. -/
theorem control : QuietBeforeAnyApproval tellMerger := by
  unfold QuietBeforeAnyApproval
  decide +kernel

/-- The control on the same task once its approval reset: the copy holds the merger. -/
theorem control_here :
    (tellMerger { legacy with s.pullRequest.resetWhy := "a review was dismissed" } 0).s.pullRequest.mergerTold =
      "hold@h2" := by
  decide +kernel

/-- info: 'Workflow.Faults.MergerHoldsPreUpgrade.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.MergerHoldsPreUpgrade.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergerHoldsPreUpgrade.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergerHoldsPreUpgrade.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.MergerHoldsPreUpgrade
