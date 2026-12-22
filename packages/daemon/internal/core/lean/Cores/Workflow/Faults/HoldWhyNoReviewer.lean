import Cores.Workflow.Witnesses.Round

/-!
# HoldWhyNoReviewer: a merger with no reviewer's step is told to wait for an approval

The planted fault of `holdWhy` before c2101c3a (Go `core/workflow/approval.go:129-142` at c2101c3a; at 896d456b its
first case read `!pr.Approval.Yes` alone): the merger is told that its approval reads no wherever it does, also on a
line with no reviewer's step, where no review can ever set it, and a stale step that runs again goes unnamed. Since
c2101c3a the approval is named only where the line has a reviewer's step (`rolePlace(t, Reviewer) != 0`).

- `NamesStaleSteps`: on a line of implement (1) and merge (2), the task at its merge with its implementation step
  owed again in place, its own pull request `acme/app#7` open at `h2` with an approval that reads no, the hold names
  the stale step.
- `fires`: the old `holdWhy` names the approval. `refutes`: it breaks `NamesStaleSteps`.
- `control`: the copy meets it; `control_here`: on `Witnesses/Round.lean`'s line, which has a reviewer's step, the copy
  still names the approval that reads no.
-/

namespace Workflow.Faults.HoldWhyNoReviewer

open Workflow Workflow.Witnesses.Round
open Workflow.Rows.Fixtures (task implementer)

/-- The copy's `holdWhy` before c2101c3a: the approval is named whatever the line holds. -/
def holdWhyOld (pr : PullRequest) (t : Task) : String :=
  if !pr.approval.yes then
    let why := if pr.resetWhy == "" then "" else s!" ({pr.resetWhy})"
    s!"its approval reads no{why}; a review that approves the head sets it to yes"
  else if !t.reruns.isEmpty then "a step whose pass went stale runs again"
  else s!"the approval reads yes at head {pr.head}"

/-- Task `a` at its merge (2) on a line with no reviewer's step, its implementation step (1) owed again in place. -/
def staleUnreviewed : Task := { task "a" [implementer, merger] 2 with reruns := [1] }

/-- c2101c3a: on a line with no reviewer's step the hold names the stale step, not an approval. -/
def NamesStaleSteps (hw : PullRequest → Task → String) : Prop :=
  hw (pull "h2" MergeStateClean) staleUnreviewed = "a step whose pass went stale runs again"

/-- The fault fires: the old `holdWhy` names the approval that no review can set. -/
theorem fires :
    holdWhyOld (pull "h2" MergeStateClean) staleUnreviewed ≠ "a step whose pass went stale runs again" ∧
      holdWhyOld (pull "h2" MergeStateClean) staleUnreviewed =
        "its approval reads no; a review that approves the head sets it to yes" := by
  decide +kernel

/-- CLOSED: `NamesStaleSteps` refuses the old `holdWhy`. -/
theorem refutes : ¬ NamesStaleSteps holdWhyOld := fun h => fires.1 h

/-- The control: the copy meets `NamesStaleSteps`. -/
theorem control : NamesStaleSteps holdWhy := by
  unfold NamesStaleSteps
  decide +kernel

/-- The control on a line with a reviewer's step: the copy names the approval that reads no. -/
theorem control_here :
    holdWhy (pull "h2" MergeStateClean) (task "a" line 3) =
      "its approval reads no; a review that approves the head sets it to yes" := by
  decide +kernel

/-- info: 'Workflow.Faults.HoldWhyNoReviewer.fires' depends on axioms: [propext] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HoldWhyNoReviewer.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HoldWhyNoReviewer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldWhyNoReviewer.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.HoldWhyNoReviewer
