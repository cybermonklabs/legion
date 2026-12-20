import Cores.Workflow.Witnesses.RoundMembers

/-!
# WaitsOutsideRound: a linked draft's approval holds the round's wait on GitHub

CoreDeletions' gap 8, the wait: `roundWaitsAll` is the copy's `roundWaits` reading every open linked pull request (the
conjunct `mergesInRound pr false` gone), as the copy did before INFRA-6532's commit H, where the engine owes no read of
GitHub's merge state for a linked pull request outside the round (`mergeStateOwed`, `workflow/review.go:2097` at
3e5132c7). On `Witnesses.RoundMembers`' issue whose only approval waiting on its merge state is the linked draft
`o/r#9`'s, the planted wait holds, and it holds no longer once `o/r#9`, still a draft, holds no decision.

- `refutes`: `DraftsWaitNothing` refuses it.
- `control`: the copy keeps `DraftsWaitNothing` over every state (`roundWaits_drafts`); `control_here` reads it on the
  same issue, where the copy waits for nothing, and with `o/r#9` a member, where both wait.
-/

namespace Workflow.Faults.WaitsOutsideRound

open Workflow Workflow.RoundRules Workflow.RoundMembers Workflow.Witnesses.RoundMembers

/-- The copy's `roundWaits` reading every open linked pull request, a draft among them. -/
def roundWaitsAll (s : State) (t : Task) : Bool :=
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  roundStands t &&
    (s.pullRequest.state != "" && deferredFor row s.pullRequest ||
     s.pullRequest.state != "" && roundWaitsOnMergeState row.decision s.pullRequest true ||
     worksLinks t && s.linked.any fun pr =>
       pr.state == PullRequestOpen && roundWaitsOnMergeState pr.decision pr false)

/-- Task `a` of the issue. -/
def taskA : Task := (withLinked true approvedBy).tasks.getD 0 default

/-- The fault fires: the draft's approval holds the planted wait, which a draft with no decision does not. -/
theorem fires :
    roundWaitsAll (withLinked true approvedBy) taskA = true ∧
      roundWaitsAll { withLinked true approvedBy with linked := [linked9 true] } taskA = false := by
  decide +kernel

/-- CLOSED: `DraftsWaitNothing` refuses the planted wait: the two states differ only in the draft `o/r#9`. -/
theorem refutes : ¬ DraftsWaitNothing roundWaitsAll := fun h => by
  have e := h (withLinked true approvedBy) taskA [linked9 true] ⟨Or.inr ⟨rfl, rfl⟩, trivial⟩
  exact absurd (fires.1.symm.trans (e.symm.trans fires.2)) (by decide)

/-- The control: the copy keeps `DraftsWaitNothing` over every state. -/
theorem control : DraftsWaitNothing roundWaits := roundWaits_drafts

/-- The control on the same issue: the copy's round waits for nothing where `o/r#9` is a draft; where it is a member,
the copy and the plant both wait. -/
theorem control_here :
    roundWaits (withLinked true approvedBy) taskA = false ∧ roundWaits (withLinked false approvedBy) taskA = true ∧
      roundWaitsAll (withLinked false approvedBy) taskA = true := by
  decide +kernel

/-- info: 'Workflow.Faults.WaitsOutsideRound.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.WaitsOutsideRound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.WaitsOutsideRound.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.WaitsOutsideRound.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.WaitsOutsideRound
