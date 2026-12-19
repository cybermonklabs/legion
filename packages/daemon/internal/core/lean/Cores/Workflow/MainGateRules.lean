import Cores.Workflow.GateRules

namespace Workflow.MainGate

open SettleAttest

/-- The gate counts a task as finished if it is done, verifying, or passed on main. -/
theorem inputDone_iff (u : Task) :
    inputDone u = true ↔ u.state = TaskDone ∨ u.state = TaskVerifying ∨ (u.state = TaskPassed ∧ onMain u = true) := by
  unfold inputDone isDone standsOnMain stepsPassed
  by_cases hp : u.state = TaskPassed
  · simp [hp, TaskPassed, TaskDone, TaskVerifying]
  · by_cases hv : u.state = TaskVerifying
    · simp [hv]
    · by_cases hd : u.state = TaskDone
      · simp [hd]
      · simp [hp, hv, hd]

/-- On main, the gate opens exactly when every other task is finished after the finish pass. -/
theorem mergeAttested_on_main (st : Stepping) (ti : Nat)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = true) :
    (mergeAttested st ti).1 = true ↔
      ∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        inputDone u = true := by
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  exact ⟨fun h => h.1, fun h => ⟨h, Or.inl hm⟩⟩

/-- A current failure that would return an on-main tester is refused as a failure on main. -/
theorem b_on_main_attester_cannot_fail (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (late : Bool) (hm : onMain t = true) (hf : returnsTask t row r = true) :
    attestationOf s t row entry r true late = ([], "FAILED_INPUTS_ON_MAIN", ownOnMainWords t.id) := by
  simp [attestationOf, ownOnMainFailure, hm, hf]

/-- info: 'Workflow.MainGate.inputDone_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputDone_iff
/-- info: 'Workflow.MainGate.mergeAttested_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_on_main
/-- info: 'Workflow.MainGate.b_on_main_attester_cannot_fail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms b_on_main_attester_cannot_fail

end Workflow.MainGate
