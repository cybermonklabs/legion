import Cores.Workflow.StaleGate

/-!
# StaleNarrowed: the merge's reruns narrowed to the review and testing phases, a stale plan review never runs again

The narrowing LEGION rejected on 2026-12-18 (18:41Z: "keep the broad selection; there is no contradiction"): the steps
that run again at the merge when the approval resets are the steps at the review and testing phases, and the generic steps
(`StepPhase`) of those types. A plan step runs at the phase of its role (Go `plan/plan.go:664-668`), so a planner-role
review runs at planning and is left out, yet it attests (Go `record/attestations.go:18-19`; `attestedInputs`) and the
merge's gate waits for its current pass (`attesterCovered`, read by `mergeAttested`; INFRA-3570 R13, R24). Task `a`
implements (1), its plan's review attests after that (2), and it merges (3).

- `refutes`: `GateRerun` refuses the narrowed selection: the gate reads attested inputs at the plan review's place, which
  the selection leaves out.
- `stalls`: the stall itself. After the approval resets with the narrowed selection, task `a` runs nothing again, while
  the gate reads attested inputs at place 2 (a step place with input `a`), so it waits for a pass at the head that no
  step makes. The copy's selection runs place 2 again.
- `control`: the copy meets it (`gate_places_rerun`); `control_here` reads it on the same task: the copy keeps place 2.
-/

namespace Workflow.Faults.StaleNarrowed

open Workflow Workflow.StaleGate
open Workflow.Rows.Fixtures (lineStep implementer task)
open Workflow.Witnesses.Round (merger atMerge approval stepping)

/-- The narrowed selection: the review and testing phases, and the generic steps of those types, before the merge. -/
def stalePlaces (_s : State) (t : Task) (testing : Bool) : List Int64 :=
  placesFrom (fun step => !step.owner &&
    (step.phase == Reviewing || testing && step.phase == Testing ||
      step.phase == StepPhase && (step.type == TypeReview || testing && step.type == TypeTesting)))
    t.line 1 |>.filter (· < mergePlace t)

/-- A planner-role review that attests, at planning. -/
def planReview : LineStep := lineStep Planning Planner false true TypeReview

/-- Implement (1), the plan's review (2), merge (3). -/
def line : List LineStep := [implementer, planReview, merger]

/-- Task `a` at its merge on `line`, on a plan that attests, the approval of its own pull request reading yes. -/
def atMergeHere : State := { atMerge (approval true) with attests := true, tasks := [task "a" line 3] }

def taskA : Task := atMergeHere.tasks.getD 0 default

/-- The fault fires: the gate reads attested inputs at the plan review's place 2, before the merge, of the type review,
and the narrowed selection leaves it out. -/
theorem fires :
    atMergeHere.attests = true ∧ (2 : Int64) < mergePlace taskA ∧ isStepPlace taskA 2 = true ∧
    attestedInputs atMergeHere taskA 2 ≠ [] ∧ (false = true ∨ (stepAt taskA 2).1.type = TypeReview) ∧
    (2 : Int64) ∉ stalePlaces atMergeHere taskA false := by
  decide +kernel

/-- CLOSED: `GateRerun` refuses a selection that leaves out a place the gate waits on. -/
theorem refutes : ¬ GateRerun stalePlaces := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := fires
  exact h6 (h atMergeHere taskA false 2 h1 h2 h3 h4 h5)

/-- The approval of task `a` resets at its merge on a dismissal, its stale steps those the narrowed selection gives. -/
def endedNarrow : Stepping :=
  resetApproval (stepping atMergeHere) 0 "a review was dismissed" (stalePlaces atMergeHere taskA false) false

/-- The stall: after the narrowed reset, task `a` runs nothing again, while the gate reads attested inputs at place 2.
The copy's selection runs place 2 again. -/
theorem stalls :
    (endedNarrow.s.tasks.getD 0 default).reruns = [] ∧
    isStepPlace (endedNarrow.s.tasks.getD 0 default) 2 = true ∧
    attestedInputs endedNarrow.s (endedNarrow.s.tasks.getD 0 default) 2 = ["a"] ∧
    ((resetApproval (stepping atMergeHere) 0 "a review was dismissed"
      (Workflow.stalePlaces atMergeHere taskA false) false).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

theorem control : GateRerun Workflow.stalePlaces := gate_places_rerun

/-- The control on the same task: the copy keeps the plan review's place. -/
theorem control_here : (2 : Int64) ∈ Workflow.stalePlaces atMergeHere taskA false := by
  decide +kernel

/-- info: 'Workflow.Faults.StaleNarrowed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StaleNarrowed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StaleNarrowed.stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stalls
/-- info: 'Workflow.Faults.StaleNarrowed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StaleNarrowed.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.StaleNarrowed
