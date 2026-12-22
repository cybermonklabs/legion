import Cores.Workflow.Witnesses.Round

/-!
# OwnApprovalAnyReview: an approval of one head lets a review of another stand

The planted fault of `approvalStands` before c2101c3a (at 896d456b `reviewed == pr.Head || own && pr.Approval.Yes`): on
the task's own pull request an approval that reads yes let any reviewed head stand for the round, so after a forward
merge of main a review of an earlier commit, which the approval never covered, still ended review. Since c2101c3a the
kept approval carries only its own reviewed head through forward merges (Go `core/workflow/review.go:287-290` at
c2101c3a: `reviewed == pr.Approval.Head`; `TestOnlyTheApprovedOriginOrCurrentHeadCanEndReviewAfterAForwardMerge`).

Task `a`'s own pull request `acme/app#7`, approved at `h2`, now at `h3` after a forward merge, no push on its way.

- `StandsOnlyAtApprovedHead`: a review of `h1` does not stand for the round.
- `fires`: the old `approvalStands` lets it stand. `refutes`: it breaks `StandsOnlyAtApprovedHead`.
- `control`: the copy meets it; `control_here`: only the completion's approved head stands on the task's own pull request.
-/

namespace Workflow.Faults.OwnApprovalAnyReview

open Workflow Workflow.Witnesses.Round

/-- The copy's `approvalStands` before c2101c3a: an own approval that reads yes stands for any reviewed head. -/
def approvalStandsOld (pr : PullRequest) (own : Bool) (reviewed : String) : Bool :=
  reviewed != "" && (reviewed == pr.head || own && pr.approval.yes) && !codeOnItsWay pr

/-- The pull request approved at `h2`, at `h3` after a forward merge of main. -/
def forwarded : PullRequest := { pull "h3" MergeStateClean with approval := { yes := true, head := "h2" } }

/-- c2101c3a: on the own pull request, a review of a head neither current nor approved does not stand. -/
def StandsOnlyAtApprovedHead (stands : PullRequest → Bool → String → Bool) : Prop :=
  stands forwarded true "h1" = false

/-- The fault fires: the old `approvalStands` lets the review of `h1` stand. -/
theorem fires : approvalStandsOld forwarded true "h1" ≠ false ∧ approvalStandsOld forwarded true "h1" = true := by
  decide +kernel

/-- CLOSED: `StandsOnlyAtApprovedHead` refuses the old `approvalStands`. -/
theorem refutes : ¬ StandsOnlyAtApprovedHead approvalStandsOld := fun h => fires.1 h

/-- The control: the copy meets `StandsOnlyAtApprovedHead`. -/
theorem control : StandsOnlyAtApprovedHead approvalStands := by
  unfold StandsOnlyAtApprovedHead
  decide +kernel

/-- The approved head stands. The current head stands only after its own approval (`core/workflow/review.go:320–321`). -/
theorem control_here :
    approvalStands forwarded true "h2" = true ∧ approvalStands forwarded true "h3" = false ∧
      approvalStands { forwarded with approval.head := "h3" } true "h3" = true := by
  decide +kernel

/-- info: 'Workflow.Faults.OwnApprovalAnyReview.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.control' does not depend on any axioms -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.control_here' does not depend on any axioms -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.OwnApprovalAnyReview
