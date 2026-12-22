import Cores.Workflow.Witnesses.Round

/-!
# LegacyApprovalDropped: a forward merge at the merge forgets the approval saved before the upgrade

The planted fault of `changeOn` before c2101c3a (at 896d456b the own pull request's change went to `resetOn` alone): a
task already at its merge before the upgrade has no saved approval, and a forward head move there (no new work) left
it reading no, so its merger waited for a review no running round could give. Since c2101c3a such a move carries a
pre-upgrade approval that the reviewer's row recorded for the head the move started from, and otherwise owes the
reviewer's step again in place (`carryLegacyApproval`, Go `core/workflow/approval.go:531-550` at c2101c3a, called at
`:512-514`; `TestAMergeWithoutAStoredApprovalCanStillProceed`).

Task `a` of `Witnesses/Round.lean` at its merge (3), its own pull request `acme/app#7` open at `h2` with no saved
approval, the reviewer's row approving `h2`; the pull request moves forward to `h3` (a merge of main).

- `CarriesLegacyApproval`: the approval reads yes at `h2`, the approved head, after the move.
- `fires`: the old `changeOn` leaves it reading no. `refutes`: it breaks `CarriesLegacyApproval`.
- `control`: the copy meets it; `control_here`: where the reviewer's row approved another head (`h1`) the copy owes
  the reviewer's step again in place, naming why.
-/

namespace Workflow.Faults.LegacyApprovalDropped

open Workflow Workflow.Witnesses.Round

/-- The copy's `changeOn` before c2101c3a: no legacy approval is carried. -/
def changeOnOld (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Stepping := Id.run do
  let pr := p.pullRequest
  if st.s.ownsPullRequest pr then
    let old := st.s.pullRequest
    let st := { st with s.pullRequest := { pr with approval := old.approval, resetWhy := old.resetWhy,
                                                   mergerTold := old.mergerTold, seenAt := old.seenAt,
                                                   seenId := old.seenId } }
    let st := if p.newWork then resetOn st ti (.change old st.s.pullRequest true) else st
    return tellMerger st ti
  let (li, found) := linkedIndex st.s.linked pr.repo pr.number
  if !found then return st
  let old := st.s.linked.getD li default
  let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
  let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
    { pr with decision := takenBack pr.decision } else pr
  return { st with s.linked := st.s.linked.set li pr }

/-- A completed review's approval of `head`. -/
def approvedAt (head : String) : Row :=
  let row := priorReview VerdictPass
  { row with commit := head, decision := { row.decision with head } }

/-- Task `a` at its merge with no saved approval, the reviewer's row approving `head`. -/
def legacyApproved (head : String) : Stepping := stepping { atMerge (approval false) with rows := [approvedAt head] }

/-- The move of `acme/app#7` forward to `h3`, a merge of main. -/
def forward : PullRequestEvent :=
  { task := "a", pullRequest := { pull "h3" MergeStateClean with base := "main" }, tells := false }

/-- c2101c3a: a forward move from the head a pre-upgrade approval names carries that approval. -/
def CarriesLegacyApproval (ch : Stepping → Nat → PullRequestEvent → Stepping) : Prop :=
  (ch (legacyApproved "h2") 0 forward).s.pullRequest.approval = { yes := true, head := "h2" }

/-- The fault fires: the old `changeOn` leaves the approval reading no. -/
theorem fires :
    (changeOnOld (legacyApproved "h2") 0 forward).s.pullRequest.approval ≠ { yes := true, head := "h2" } ∧
      (changeOnOld (legacyApproved "h2") 0 forward).s.pullRequest.approval.yes = false := by
  decide +kernel

/-- CLOSED: `CarriesLegacyApproval` refuses the old `changeOn`. -/
theorem refutes : ¬ CarriesLegacyApproval changeOnOld := fun h => fires.1 h

/-- The control: the copy meets `CarriesLegacyApproval`. -/
theorem control : CarriesLegacyApproval changeOn := by
  unfold CarriesLegacyApproval
  decide +kernel

/-- The control: where the reviewer's row approved another head the copy owes the reviewer's step again, and why. -/
theorem control_here :
    (changeOn (legacyApproved "h1") 0 forward).s.tasks.map (·.reruns) = [[2]] ∧
      (changeOn (legacyApproved "h1") 0 forward).s.pullRequest.resetWhy = "no recorded approval names the prior head" ∧
      (changeOn (legacyApproved "h1") 0 forward).s.pullRequest.approval.yes = false := by
  decide +kernel

/-- info: 'Workflow.Faults.LegacyApprovalDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.LegacyApprovalDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LegacyApprovalDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.LegacyApprovalDropped.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.LegacyApprovalDropped
