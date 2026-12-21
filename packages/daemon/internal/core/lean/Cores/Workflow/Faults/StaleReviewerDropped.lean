import Cores.Workflow.StaleGate

/-!
# StaleReviewerDropped: the merge's reruns are the gate's places alone, the approval's reviewer never runs again

The selection `S3Sheet.GateTie` found stalls on 2026-12-18: on a plan that attests, the places at which the gate reads
attested inputs, and not the reviewer's. The merger merges only while the approval reads yes (A8), and only the
reviewer's run again at the merge sets it to yes again (`reviewOn` at `reviewRerun`), so where the gate reads nothing at
the reviewer's step a reset of the approval runs nothing again and the merger holds for ever (INFRA-6532 R7, G4). Line
(a): task `a` implements (1), its review attests (2), it implements again (3), and it merges (4); the gate reads no
attested inputs at the review, which is before the last implementation step.

- `refutes`: `ResetRerunsReviewer` refuses the gate-only selection: the approval resets and the reviewer's step joins
  no rerun, and nothing is owed at its place.
- `control`: the copy meets it (`resetApproval_reruns_reviewer`); `control_here` reads it on the same task: the
  reviewer's step runs again and is owed.
-/

namespace Workflow.Faults.StaleReviewerDropped

open Workflow Workflow.StaleGate
open Workflow.Witnesses.Round (stepping)

/-- The gate's places alone on a plan that attests, without the reviewer's. -/
def stalePlaces (s : State) (t : Task) (testing : Bool) : List Int64 :=
  if s.attests then
    (placesFrom (fun _ => true) t.line 1).filter fun p =>
      p < mergePlace t && isStepPlace t p && !(attestedInputs s t p).isEmpty &&
        (testing || (stepAt t p).1.type == TypeReview)
  else typedStalePlaces t testing

/-- Task `a` at its merge on line (a), on a plan that attests, the approval of its own pull request reading yes. -/
def here : Stepping := stepping (approvedAt true reviewerEarlyLine)

def why : String := "a new commit that is no merge of main"

/-- The fault fires: the approval of task `a` resets at its merge, its reviewer's step (2) a step place before the
merge, and with the gate-only selection that step joins no rerun and nothing is owed at its place. -/
theorem fires :
    0 < here.s.tasks.length ∧ standing (here.s.tasks.getD 0 default) = Merging ∧ here.s.attests = true ∧
    here.s.pullRequest.approval.yes = true ∧
    rolePlace (here.s.tasks.getD 0 default) Reviewer < mergePlace (here.s.tasks.getD 0 default) ∧
    isStepPlace (here.s.tasks.getD 0 default) (rolePlace (here.s.tasks.getD 0 default) Reviewer) = true ∧
    rolePlace (here.s.tasks.getD 0 default) Reviewer ∉
      ((resetApproval here 0 why (stalePlaces here.s (here.s.tasks.getD 0 default) true) true).s.tasks.getD 0
        default).reruns ∧
    ¬ OwesAt (resetApproval here 0 why (stalePlaces here.s (here.s.tasks.getD 0 default) true) true).effects 2 := by
  decide +kernel

/-- CLOSED: `ResetRerunsReviewer` refuses a reset that does not run the reviewer's step again. -/
theorem refutes : ¬ ResetRerunsReviewer stalePlaces := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -⟩ := fires
  exact h7 (h here 0 why true h1 h2 h3 h4 h5 h6)

theorem control : ResetRerunsReviewer Workflow.stalePlaces := resetApproval_reruns_reviewer

/-- The control on the same task: the copy runs the reviewer's step at place 2 again, and owes it. -/
theorem control_here :
    (2 : Int64) ∈
      ((resetApproval here 0 why (Workflow.stalePlaces here.s (here.s.tasks.getD 0 default) true) true).s.tasks.getD 0
        default).reruns ∧
    OwesAt (resetApproval here 0 why (Workflow.stalePlaces here.s (here.s.tasks.getD 0 default) true) true).effects
      2 := by
  decide +kernel

/-- info: 'Workflow.Faults.StaleReviewerDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StaleReviewerDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StaleReviewerDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.StaleReviewerDropped.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.StaleReviewerDropped
