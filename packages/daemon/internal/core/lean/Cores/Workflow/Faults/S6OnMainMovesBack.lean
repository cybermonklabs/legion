import Cores.Workflow.S6Cases

/-!
# S6OnMainMovesBack: a move back that reads no task's work on main

`backward` here judges the move as if no task's work were on main (`clearMain`): the guard without its refusal of a
merged change, the shape a move back takes if its read of `onMainByOwnPullRequest` is lost. `fires` is the plant on a
task whose own pull request merged: it moves the task back. `control` is the copy on the same move: it refuses.
-/

namespace Workflow.Faults.S6OnMainMovesBack

open Workflow Workflow.Witness Workflow.S6Cases

/-- The state with no task's work on main. -/
def clearMain (s : State) : State := { s with tasks := s.tasks.map fun t => { t with pullState := "" } }

/-- The copy's move back, judged on a state with no task's work on main. -/
def backward (s : State) (at_ : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge (clearMain s) b with
  | .refused status code words => refuse { s, effects := [], «at» := at_ } status code words
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» := at_ } ti target b
    (st.s, st.effects)

/-- The copy, but a move back reads no task's work on main. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventBackward then backward s e.«at» e.backward else Workflow.step s e

/-- The plant moves back a task whose own pull request merged. -/
theorem fires : (step mergedAt3 (NewBackward 200 testerBack)).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- The control: the copy refuses the same move and leaves the task. -/
theorem control : (Workflow.step mergedAt3 (NewBackward 200 testerBack)).1.tasks = mergedAt3.tasks := by
  decide +kernel

/-- CLOSED: `OnMainUnchanged` (G1) refuses the plant. -/
theorem refutes : ¬ OnMainUnchanged step := by
  intro h
  have hk := h mergedAt3 (NewBackward 200 testerBack) (Or.inl rfl) (by decide) 0 (by decide) (by decide +kernel)
  revert hk
  decide +kernel

/-- info: 'Workflow.Faults.S6OnMainMovesBack.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6OnMainMovesBack.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6OnMainMovesBack.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6OnMainMovesBack
