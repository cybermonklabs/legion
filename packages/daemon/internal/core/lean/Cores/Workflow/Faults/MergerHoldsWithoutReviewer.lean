import Cores.Workflow.Witnesses.Round

/-!
# MergerHoldsWithoutReviewer: a merge whose line has no reviewer's step holds for an approval nothing gives

The planted fault of `tellMerger` before c2101c3a (at 896d456b `merges := pr.Approval.Yes && len(t.Reruns) == 0`):
the merger merges only on an approval that reads yes, also where the task's line has no reviewer's step, so that no
round ever sets the approval and the merger is told to hold for ever. Since c2101c3a a line with no reviewer's step
merges once no stale step runs again (`needsReview`, Go `core/workflow/approval.go:150` and `:156` at c2101c3a), in its
own words (`approval.go:174-176`).

Task `a` on a line of two steps, implement (1) and merge (2), standing at its merge, its own pull request `acme/app#7`
open at `h2`, the approval reading no, no stale step.

- `MergesWithoutReviewer`: the merger of that task is told it may merge `h2`.
- `fires`: the old `tellMerger` tells it to hold. `refutes`: the old function breaks `MergesWithoutReviewer`.
- `control`: the copy meets it; `control_here`: the copy's words name no approval.
-/

namespace Workflow.Faults.MergerHoldsWithoutReviewer

open Workflow Workflow.Witnesses.Round
open Workflow.Rows.Fixtures (task issue run implementer)

/-- The copy's `tellMerger` before c2101c3a: the merge reads the approval whatever the line holds. -/
def tellMergerOld (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let merges := pr.approval.yes && t.reruns.isEmpty
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words := if merges then mergeMayWords pr pr.head else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

/-- Implement (1) and merge (2): no reviewer's step. -/
def unreviewedLine : List LineStep := [implementer, merger]

/-- Task `a` at its merge on `unreviewedLine`, its own pull request open at `h2`, the approval reading no. -/
def unreviewed : Stepping :=
  stepping { issue [task "a" unreviewedLine 2] [run "a" 1 Implementer 1] with pullRequest := pull "h2" MergeStateClean }

/-- c2101c3a: at a merge whose line has no reviewer's step and no stale step, the merger is told it may merge. -/
def MergesWithoutReviewer (tell : Stepping → Nat → Stepping) : Prop :=
  (tell unreviewed 0).s.pullRequest.mergerTold = "merge@h2"

/-- The fault fires: the old `tellMerger` tells the merger to hold at `h2`. -/
theorem fires :
    (tellMergerOld unreviewed 0).s.pullRequest.mergerTold ≠ "merge@h2" ∧
      (tellMergerOld unreviewed 0).s.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-- CLOSED: `MergesWithoutReviewer` refuses the old `tellMerger`. -/
theorem refutes : ¬ MergesWithoutReviewer tellMergerOld := fun h => fires.1 h

/-- The control: the copy meets `MergesWithoutReviewer`. -/
theorem control : MergesWithoutReviewer tellMerger := by
  unfold MergesWithoutReviewer
  decide +kernel

/-- The control on the same state: the copy's words name no approval. -/
theorem control_here :
    (tellMerger unreviewed 0).effects.map (·.message.body) =
      ["No stale step remains for pull request acme/app#7: merge head h2 only."] := by
  decide +kernel

/-- info: 'Workflow.Faults.MergerHoldsWithoutReviewer.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.MergerHoldsWithoutReviewer.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergerHoldsWithoutReviewer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergerHoldsWithoutReviewer.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.MergerHoldsWithoutReviewer
