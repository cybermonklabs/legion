import Cores.Workflow.Witnesses.Round

/-!
# LinkedMarksKept: a reviewer's new entry keeps a linked pull request's per-round notice marks

The planted fault of `withoutLinkedDecisions` before c2101c3a (at 896d456b it cleared the linked decisions only where
one of them was held, `decisionHeld`): a linked decision holding only a review id, an entry, a base or a told or stuck
mark survived the reviewer's new entry, so the round's linked notice, marked as told, was never told again on the new
round. Since c2101c3a any of those marks counts, and a new reviewer entry forgets them all (Go
`core/workflow/review.go:1019-1032` at c2101c3a; `TestLinkedRoundNoticeIsToldAgainAfterReviewerRestart`).

A linked pull request `o/r#9` open at `l1` whose decision holds only a stuck mark of the previous round.

- `ForgetsMarks`: after the new entry its decision holds no stuck mark.
- `fires`: the old function keeps the mark. `refutes`: it breaks `ForgetsMarks`.
- `control`: the copy meets it; `control_here`: the copy clears the whole decision, and leaves a list with no marks as
  it is.
-/

namespace Workflow.Faults.LinkedMarksKept

open Workflow

/-- The copy's `withoutLinkedDecisions` before c2101c3a: only a held decision clears the list. -/
def withoutLinkedDecisionsOld (linked : List PullRequest) : List PullRequest :=
  if !linked.any (fun pr => decisionHeld pr.decision) then linked
  else linked.map fun pr => { pr with decision := default }

/-- `o/r#9` open at `l1`, with no decision. -/
def linkedPull : PullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "l1", repo := "o/r", number := 9 }

/-- `linkedPull` whose decision holds only the stuck mark of the previous round's linked notice. -/
def marked : List PullRequest :=
  [{ linkedPull with decision := { (default : ReviewDecision) with stuck := ["undecided@l1"] } }]

/-- c2101c3a: a reviewer's new entry leaves no linked stuck mark. -/
def ForgetsMarks (w : List PullRequest → List PullRequest) : Prop :=
  (w marked).map (·.decision.stuck) = [[]]

/-- The fault fires: the old function keeps the stuck mark. -/
theorem fires :
    (withoutLinkedDecisionsOld marked).map (·.decision.stuck) ≠ [[]] ∧
      (withoutLinkedDecisionsOld marked).map (·.decision.stuck) = [["undecided@l1"]] := by
  decide +kernel

/-- CLOSED: `ForgetsMarks` refuses the old function. -/
theorem refutes : ¬ ForgetsMarks withoutLinkedDecisionsOld := fun h => fires.1 h

/-- The control: the copy meets `ForgetsMarks`. -/
theorem control : ForgetsMarks withoutLinkedDecisions := by
  unfold ForgetsMarks
  decide +kernel

/-- The control: the copy clears the whole decision, and leaves a list with no marks as it is. -/
theorem control_here :
    withoutLinkedDecisions marked = [linkedPull] ∧ withoutLinkedDecisions [linkedPull] = [linkedPull] := by
  decide +kernel

/-- info: 'Workflow.Faults.LinkedMarksKept.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.LinkedMarksKept.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LinkedMarksKept.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LinkedMarksKept.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.LinkedMarksKept
