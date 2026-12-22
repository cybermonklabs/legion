import Cores.Workflow.Witnesses.Round

/-!
# ResetOnApprovedHead: a return to the head the approval approved resets it

The planted fault of `resetBy` before c2101c3a (at 896d456b `e.work && e.new.Head != e.old.Head`): every head change
without a forward merge of main reset the approval, a force-push back to the very head the approval approved included,
so the reviewer's step ran again over a head it had already approved. Since c2101c3a an approval that reads yes at its
approved head (`Approval.head`) is kept where the head returns there (Go `core/workflow/approval.go:244-247` at
c2101c3a; `TestReturningToTheApprovedHeadKeepsApproval`).

Task `a`'s own pull request `acme/app#7`, approved at `h2` and pushed on to `h3` without a merge of main, is pushed back
to `h2`.

- `KeepsReturnToApprovedHead`: that push is no reset event.
- `fires`: the old `resetBy` resets on it. `refutes`: it breaks `KeepsReturnToApprovedHead`.
- `control`: the copy meets it; `control_here`: a push to any other head (`h4`) still resets, in c2101c3a's words.
-/

namespace Workflow.Faults.ResetOnApprovedHead

open Workflow Workflow.Witnesses.Round

/-- The copy's `resetBy` before c2101c3a. -/
def resetByOld : OwnEvent → Option (String × Bool)
  | .review rv =>
    if rv.state == "dismissed" then some ("a review was dismissed", false)
    else if rv.state == DecisionChangesRequested then some ("a request for changes", false)
    else none
  | .change old new work =>
    if work && new.head != old.head then
      some ("a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true)
    else none

/-- The pull request approved at `h2`, now at `h3`. -/
def approvedAway : PullRequest := { pull "h3" MergeStateClean with approval := { yes := true, head := "h2" } }

/-- c2101c3a: a push back to the approved head, without a merge of main, is no reset event. -/
def KeepsReturnToApprovedHead (rb : OwnEvent → Option (String × Bool)) : Prop :=
  rb (.change approvedAway (pull "h2" MergeStateClean) true) = none

/-- The fault fires: the old `resetBy` resets on the push back to `h2`. -/
theorem fires :
    resetByOld (.change approvedAway (pull "h2" MergeStateClean) true) ≠ none ∧
      (resetByOld (.change approvedAway (pull "h2" MergeStateClean) true)).isSome = true := by
  decide +kernel

/-- CLOSED: `KeepsReturnToApprovedHead` refuses the old `resetBy`. -/
theorem refutes : ¬ KeepsReturnToApprovedHead resetByOld := fun h => fires.1 h

/-- The control: the copy meets `KeepsReturnToApprovedHead`. -/
theorem control : KeepsReturnToApprovedHead resetBy := by
  unfold KeepsReturnToApprovedHead
  decide +kernel

/-- The control: a push to another head still resets the approval, with the testers' passes stale. -/
theorem control_here :
    resetBy (.change approvedAway (pull "h4" MergeStateClean) true) =
      some ("the head changed without a forward merge of main", true) := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetOnApprovedHead.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetOnApprovedHead.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetOnApprovedHead.control' does not depend on any axioms -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetOnApprovedHead.control_here' does not depend on any axioms -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ResetOnApprovedHead
