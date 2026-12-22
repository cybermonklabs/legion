import Cores.Workflow.StaleGate

/-!
# StaleBroad: the merge's reruns selected by type on a plan that attests, a step the merge never waits for runs again

The selection before LEGION's ruling of 2026-12-18 18:37Z ("exactly those whose current pass at the head the merge's gate
waits for") on a plan that attests: the steps of the type review and, with `testing`, of the type testing, by type alone
(`typedStalePlaces`). A tester before the task's last implementation step reads no attested inputs there
(`attestedInputs`: an implementing task's own attester attests only from its last implementation step on), so the gate
never waits for its pass, yet it runs again. Task `a` tests (1), implements (2), its review attests (3), and it merges
(4); a new commit that is no merge of main resets its approval with the testing and review steps stale (Q9; INFRA-3570
spec v117, R13, with the owner's answer to D7).

- `refutes`: `RerunGated` refuses the selection by type: it runs the tester at place 1 again, and the merge waits for
  no pass there; the planted reset of the approval owes that tester first.
- `control`: the copy meets it (`reruns_gated`); `control_here` reads it on the same task: the copy runs only the review
  step at place 3 again, and owes it.
-/

namespace Workflow.Faults.StaleBroad

open Workflow Workflow.StaleGate
open Workflow.Rows.Fixtures (implementer tester task)
open Workflow.Witnesses.Round (reviewer merger atMerge approval stepping)

/-- The selection by type, also on a plan that attests. -/
def stalePlaces (_s : State) (t : Task) (testing : Bool) : List Int64 := typedStalePlaces t testing

/-- Test (1), implement (2), review (3, attests), merge (4). -/
def line : List LineStep := [tester, implementer, { reviewer with attests := true }, merger]

/-- Task `a` at its merge on `line`, on a plan that attests, the approval of its own pull request reading yes. -/
def atMergeHere : State :=
  { atMerge (approval true) with attests := true, tasks := [task "a" line 4] }

def taskA : Task := atMergeHere.tasks.getD 0 default

def why : String := "a new commit that is no merge of main"

/-- The fault fires: the selection by type runs the tester at place 1 again, where the merge waits for no pass, and the
planted reset of the approval owes it. -/
theorem fires :
    atMergeHere.attests = true ∧ (1 : Int64) ∈ stalePlaces atMergeHere taskA true ∧
    ¬ GatePlace atMergeHere taskA true 1 ∧
    OwesAt (resetApproval (stepping atMergeHere) 0 why (stalePlaces atMergeHere taskA true) true).effects 1 := by
  decide +kernel

/-- CLOSED: `RerunGated` refuses a selection that runs again a step the merge never waits for. -/
theorem refutes : ¬ RerunGated stalePlaces := fun h => by
  obtain ⟨h1, h2, h3, -⟩ := fires
  exact h3 (h atMergeHere taskA true 1 h1 h2)

theorem control : RerunGated Workflow.stalePlaces := reruns_gated

/-- The control on the same task: the copy runs only the review step at place 3 again, and owes it. -/
theorem control_here :
    Workflow.stalePlaces atMergeHere taskA true = [3] ∧
    OwesAt (resetApproval (stepping atMergeHere) 0 why (Workflow.stalePlaces atMergeHere taskA true) true).effects
      3 := by
  decide +kernel

/-- info: 'Workflow.Faults.StaleBroad.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StaleBroad.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.StaleBroad.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StaleBroad.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.StaleBroad
