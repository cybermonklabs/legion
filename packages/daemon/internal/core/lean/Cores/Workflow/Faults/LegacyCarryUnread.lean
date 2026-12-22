import Cores.Workflow.Faults.LegacyCarryNewWork

/-!
# LegacyCarryUnread: the legacy carry gives yes without the reviewer's recorded approval of the starting head

Since S3's Go c2101c3a a forward head move at the merge carries a pre-upgrade approval only where the reviewer's row
recorded an approval of exactly the head the move starts from; otherwise the reviewer's step runs again in place
(`carryLegacyApproval`, Go `core/workflow/approval.go:531-550`, the row read at `:542-545`). `ApprovalBool.lean`'s
restated (2b) and (3a) admit the carry only where that row reads so (`LegacyCarry`, through `carries`). The planted
fault is a carry that does not read the row: any forward move at the merge, with no new work, sets yes at its starting
head.

Run as the whole step through `Faults/LegacyCarryNewWork.lean`'s copy of `roundEvent` (`stepChange`). Task `a` of
`Witnesses/Round.lean` at its merge with no saved approval, the reviewer's row approving `h1`, not the head `h2` the
move to `h3` starts from.

- `fires`: the planted step sets yes at `h2`. `refutes`: it breaks the restated (2b), `YesOnlyByApprovingReview`;
  `refutes_keeps`: it breaks the restated (3a), `MergeOfMainKeeps`.
- `control`: the copy's step meets (2b), `control_keeps` (3a); `control_here`: on the same state and event the copy's
  approval reads no (it owes the reviewer's step again, `Faults/LegacyApprovalDropped.control_here`).
-/

namespace Workflow.Faults.LegacyCarryUnread

open Workflow Workflow.ApprovalBool Workflow.Faults.ApprovalBool Workflow.Witnesses.Round
open Workflow.Faults.LegacyCarryNewWork (stepChange)

/-- The planted carry: the guard of `carryLegacyApproval`, then yes at `from_`, the reviewer's row not read. -/
def carryUnread (st : Stepping) (ti : Nat) (from_ : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  let place := rolePlace t Reviewer
  if place == 0 || standing t != Merging || pr.state != PullRequestOpen || pr.approval.yes || pr.resetWhy != "" ||
      !t.reruns.isEmpty then st
  else { st with s.pullRequest.approval := { yes := true, head := from_ } }

/-- The copy's `changeOn` through the planted carry. -/
def changeOnUnread (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Stepping := Id.run do
  let pr := p.pullRequest
  if st.s.ownsPullRequest pr then
    let old := st.s.pullRequest
    let st := { st with s.pullRequest := { pr with approval := old.approval, resetWhy := old.resetWhy,
                                                   mergerTold := old.mergerTold, seenAt := old.seenAt,
                                                   seenId := old.seenId } }
    let st :=
      if p.newWork then resetOn st ti (.change old st.s.pullRequest true)
      else if old.head != pr.head then carryUnread st ti old.head
      else st
    return tellMerger st ti
  let (li, found) := linkedIndex st.s.linked pr.repo pr.number
  if !found then return st
  let old := st.s.linked.getD li default
  let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
  let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
    { pr with decision := takenBack pr.decision } else pr
  return { st with s.linked := st.s.linked.set li pr }

/-- Task `a` at its merge with no saved approval, the reviewer's row approving `h1`. -/
def elsewhere : State := withRow (atMerge (approval false)) (approvedAt "h1")

/-- The fault fires: the planted step sets yes at `h2`, which no row approved. -/
theorem fires :
    elsewhere.pullRequest.approval.yes = false ∧
      (stepChange changeOnUnread elsewhere (reopened "h3")).1.pullRequest.approval =
        { yes := true, head := "h2" } := by
  decide +kernel

/-- The move is no legacy carry: the reviewer's row approved another head than the one the move starts from. -/
theorem unread_carries_not :
    carries elsewhere (taskIndex elsewhere.tasks (reopened "h3").pullRequest.task).1 (reopened "h3").pullRequest =
      false := by
  decide +kernel

/-- CLOSED: the restated (2b) refuses the planted step. -/
theorem refutes : ¬ YesOnlyByApprovingReview (stepChange changeOnUnread) := fun h => by
  have hy : (stepChange changeOnUnread elsewhere (reopened "h3")).1.pullRequest.approval.yes = true := by
    rw [fires.2]
  rcases h _ _ fires.1 hy with ⟨-, e, -⟩ | ⟨-, -, -, -, -, -, -, -, -, e⟩
  · exact absurd e (by decide)
  · rw [unread_carries_not] at e
    cases e

/-- CLOSED: the restated (3a) refuses the planted step. -/
theorem refutes_keeps : ¬ MergeOfMainKeeps (stepChange changeOnUnread) := fun h => by
  rcases h elsewhere (reopened "h3") rfl (by decide) rfl with e | ⟨⟨-, -, -, -, -, -, -, -, -, e⟩, -⟩
  · rw [fires.2] at e
    exact absurd e (by decide)
  · rw [unread_carries_not] at e
    cases e

/-- The control: the copy's step meets the restated (2b). -/
theorem control : YesOnlyByApprovingReview step := control_yes

/-- The control: the copy's step meets the restated (3a). -/
theorem control_keeps : MergeOfMainKeeps step := control_mainMerge

/-- The control on the same state and event: the copy's approval reads no. -/
theorem control_here : (step elsewhere (reopened "h3")).1.pullRequest.approval.yes = false := by
  decide +kernel

/-- info: 'Workflow.Faults.LegacyCarryUnread.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.LegacyCarryUnread.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LegacyCarryUnread.refutes_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_keeps
/-- info: 'Workflow.Faults.LegacyCarryUnread.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LegacyCarryUnread.control_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_keeps
/-- info: 'Workflow.Faults.LegacyCarryUnread.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.LegacyCarryUnread
