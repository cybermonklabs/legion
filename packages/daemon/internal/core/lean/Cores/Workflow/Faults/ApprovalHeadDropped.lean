import Cores.Workflow.Witnesses.Round

/-!
# ApprovalHeadDropped: an approval keeps no record of the head it approved

The planted fault of `startApproval` before c2101c3a (at 896d456b `Approval{Yes: true}`): a review that approves the
head of the task's own pull request set the approval to yes and recorded no head, so neither a forward merge nor a
return to the approved head could be told from a review of some other commit (`approvalStands`, `resetBy`). Since
c2101c3a the approval records the head the deciding review read (Go `core/workflow/approval.go:356-360` at c2101c3a),
and a request for changes clears both fields (`approval.go:362-364`).

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`.

- `RecordsApprovedHead`: an approval of `h2` records `h2`.
- `fires`: the old `startApproval` records no head. `refutes`: it breaks `RecordsApprovedHead`.
- `control`: the copy meets it; `control_here`: a request for changes clears an approval of `h2` to no, with no head.
-/

namespace Workflow.Faults.ApprovalHeadDropped

open Workflow Workflow.Witnesses.Round

/-- The copy's `startApproval` before c2101c3a: yes with no head, and a reset that clears `yes` alone. -/
def startApprovalOld (st : Stepping) (d : ReviewDecision) (rv : Review) : Stepping :=
  let pr := st.s.pullRequest
  if d.state == DecisionApproved then
    if d.head == "" || d.head != pr.head then st
    else { st with s.pullRequest.approval := { yes := true } }
  else if pr.approval.yes && (resetBy (.review rv)).isSome then
    { st with s.pullRequest.approval.yes := false,
              s.pullRequest.resetWhy := ((resetBy (.review rv)).getD ("", false)).1 }
  else st

/-- Task `a` at its review, its own pull request open at `h2`, the approval reading no. -/
def atReview : Stepping := stepping (at_ 2 1 MergeStateClean)

/-- The reviewer's decision that approves `h2`. -/
def approvesH2 : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }

/-- c2101c3a: a deciding review's approval of the head records that head. -/
def RecordsApprovedHead (sa : Stepping → ReviewDecision → Review → Stepping) : Prop :=
  (sa atReview approvesH2 (appReview DecisionApproved 1)).s.pullRequest.approval = { yes := true, head := "h2" }

/-- The fault fires: the old `startApproval` approves with no head. -/
theorem fires :
    (startApprovalOld atReview approvesH2 (appReview DecisionApproved 1)).s.pullRequest.approval ≠
        { yes := true, head := "h2" } ∧
      (startApprovalOld atReview approvesH2 (appReview DecisionApproved 1)).s.pullRequest.approval.head = "" := by
  decide +kernel

/-- CLOSED: `RecordsApprovedHead` refuses the old `startApproval`. -/
theorem refutes : ¬ RecordsApprovedHead startApprovalOld := fun h => fires.1 h

/-- The control: the copy meets `RecordsApprovedHead`. -/
theorem control : RecordsApprovedHead startApproval := by
  unfold RecordsApprovedHead
  decide +kernel

/-- Task `a` at its review with an approval of `h2` that reads yes. -/
def approvedAtReview : Stepping :=
  stepping { at_ 2 1 MergeStateClean with
    pullRequest := { pull "h2" MergeStateClean with approval := { yes := true, head := "h2" } } }

/-- The control: a request for changes clears the approval, its head with it, and names why. -/
theorem control_here :
    (startApproval approvedAtReview { approvesH2 with state := DecisionChangesRequested }
        (appReview DecisionChangesRequested 1)).s.pullRequest.approval = { yes := false, head := "" } ∧
      (startApproval approvedAtReview { approvesH2 with state := DecisionChangesRequested }
        (appReview DecisionChangesRequested 1)).s.pullRequest.resetWhy = "a request for changes" := by
  decide +kernel

/-- info: 'Workflow.Faults.ApprovalHeadDropped.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ApprovalHeadDropped.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ApprovalHeadDropped.control' does not depend on any axioms -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ApprovalHeadDropped.control_here' does not depend on any axioms -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ApprovalHeadDropped
