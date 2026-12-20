import Cores.Workflow.S6Cases

/-!
# S6LostWorkerSilent: a failed claim leaves its task with nobody told

`workerLost` here changes nothing: today's rule, where a claim that failed after its task was delivered opens no
obligation, so the task stays at its step with no work point and no controller point (the rule sheet's G-C3; LEGION
2026-12-17 23:11Z names it the fault). `fires` is the plant on the tester's delivered entry: nothing is owed. `control`
is the copy: it owes the entry again with its open.
-/

namespace Workflow.Faults.S6LostWorkerSilent

open Workflow Workflow.Witness Workflow.S6Cases

/-- The copy, but a lost worker changes nothing. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventWorkerLost then (s, []) else Workflow.step s e

/-- The plant leaves the tester's entry owed to nobody. -/
theorem fires : step (at_ 3) (NewWorkerLost 200 lostTester) = (at_ 3, []) ∧ (at_ 3).owed = [] := by
  decide +kernel

/-- The control: the copy owes it again. -/
theorem control : (Workflow.step (at_ 3) (NewWorkerLost 200 lostTester)).1.owed.map (·.claim) = ["t"] := by
  decide +kernel

/-- CLOSED: `LostWorkerOwed` (G4) refuses the plant. -/
theorem refutes : ¬ LostWorkerOwed step := by
  intro h
  have hk := (h (at_ 3) 200 lostTester (run 3 Tester "t" 1) (by decide +kernel) rfl rfl (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
  revert hk
  decide +kernel

/-- info: 'Workflow.Faults.S6LostWorkerSilent.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6LostWorkerSilent.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6LostWorkerSilent.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6LostWorkerSilent
