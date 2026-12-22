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
- `control`: the copy meets it; `control_here`: the approved head `h2` and the current head `h3` still stand.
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

/-- The control: the approved head and the current head stand on the same pull request. -/
theorem control_here : approvalStands forwarded true "h2" = true ∧ approvalStands forwarded true "h3" = true := by
  decide +kernel

/-- The text of `RoundRules.Stands` before c2101c3a, its push clause read through the copy's `codeOnItsWay`
(`RoundRules.codeOnItsWay_iff`): an approval of `head` stands where `head` is the pull request's head, or on the own
pull request its approval reads yes, at any head. -/
def StandsOld (pr : PullRequest) (own : Bool) (head : String) : Prop :=
  head ≠ "" ∧ (head = pr.head ∨ own = true ∧ pr.approval.yes = true) ∧ codeOnItsWay pr = false

instance (pr : PullRequest) (own : Bool) (head : String) : Decidable (StandsOld pr own head) := by
  unfold StandsOld; infer_instance

/-- The old text of `RoundRules.Stands` is false on this case: it holds for the review of `h1` after the forward merge,
where the copy's `approvalStands` (equal to the restated `Stands`, `RoundRules.approvalStands_iff`) refuses it. -/
theorem old_stands_false : StandsOld forwarded true "h1" ∧ approvalStands forwarded true "h1" = false := by
  decide +kernel

/-- info: 'Workflow.Faults.OwnApprovalAnyReview.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.control' does not depend on any axioms -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.control_here' does not depend on any axioms -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.OwnApprovalAnyReview.old_stands_false' does not depend on any axioms -/
#guard_msgs in #print axioms old_stands_false

end Workflow.Faults.OwnApprovalAnyReview
