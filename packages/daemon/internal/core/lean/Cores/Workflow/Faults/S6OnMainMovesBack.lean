import Cores.Workflow.S6Cases
import Cores.Workflow.MergedNeverBack

/-!
# S6OnMainMovesBack: a move back that reads no task's work on main, or reads it by the own pull request alone

`backward` here judges the move as if no task's work were on main (`clearMain`): the guard without its refusal of a
merged change, the shape a move back takes if its read of `onMain` is lost. `fires` is the plant on a task whose own
pull request merged: it moves the task back. `control` is the copy on the same move: it refuses.

`ownPullOnly` is the guard that refuses by the own pull request alone, before the copy's one predicate of "on main":
it refused only a task whose own pull request merged (`onMainByOwnPullRequest`), so it judges the move as if
no passed head were on main (`clearOutside`). `outside_fires` is that plant on a task whose passed head a person merged
outside its pull request: it moves the task back. `outside_control` is the copy on the same move: it refuses
(`S6Cases.outside_refused`). The plant is refuted twice: by G1 (`outside_refutes`), and by guarantee 3, work on main is
never sent back (`outside_sent_back`: `MergedNeverBack.StepMergedNeverBack`, which the copy meets,
`step_merged_never_back`), since the task it moves is on main by the ancestor route.
-/

namespace Workflow.Faults.S6OnMainMovesBack

open Workflow Workflow.Witness Workflow.S6Cases

/-- The state with no task's work on main, by either way. -/
def clearMain (s : State) : State :=
  { s with tasks := s.tasks.map fun t => { t with pullState := "", passedHeadOnMain := false } }

/-- The copy's move back, judged on a state with no task's work on main. -/
def backward (s : State) (at_ : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge (clearMain s) b with
  | .refused r => refuse { s, effects := [], «at» := at_ } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» := at_ } ti target b
    (st.s, st.effects)
  | .mergeReturn ti =>
    let st := tellMergeReturn { s, effects := [], «at» := at_ } (s.tasks.getD ti default) b.reason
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
  have hk := h mergedAt3 (NewBackward 200 testerBack) (Or.inl rfl) (by decide)
    (fun hr => absurd hr (by decide +kernel)) 0 (by decide) (by decide +kernel)
  revert hk
  decide +kernel

/-! ## The own pull request alone -/

/-- The state with no passed head on main: what the guard read before `onMain`. -/
def clearOutside (s : State) : State :=
  { s with tasks := s.tasks.map fun t => { t with passedHeadOnMain := false } }

/-- The copy's move back, judged as the guard read "on main" before `onMain`: by the own pull request alone. -/
def backwardOwnPullOnly (s : State) (at_ : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge (clearOutside s) b with
  | .refused r => refuse { s, effects := [], «at» := at_ } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» := at_ } ti target b
    (st.s, st.effects)
  | .mergeReturn ti =>
    let st := tellMergeReturn { s, effects := [], «at» := at_ } (s.tasks.getD ti default) b.reason
    (st.s, st.effects)

/-- The copy, but a move back reads "on main" by the own pull request alone. -/
def ownPullOnly (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventBackward then backwardOwnPullOnly s e.«at» e.backward else Workflow.step s e

/-- The plant moves back a task whose passed head a person merged outside its pull request. -/
theorem outside_fires : (ownPullOnly outsideAt3 (NewBackward 200 testerBack)).1.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- The control: the copy refuses the same move and leaves the task. -/
theorem outside_control : (Workflow.step outsideAt3 (NewBackward 200 testerBack)).1.tasks = outsideAt3.tasks := by
  decide +kernel

/-- CLOSED: `OnMainUnchanged` (G1) refuses the plant. -/
theorem outside_refutes : ¬ OnMainUnchanged ownPullOnly := by
  intro h
  have hk := h outsideAt3 (NewBackward 200 testerBack) (Or.inl rfl) (by decide)
    (fun hr => absurd hr (by decide +kernel)) 0 (by decide) (by decide +kernel)
  revert hk
  decide +kernel

theorem outside_contract : Rows.Contract outsideAt3 := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- CLOSED: guarantee 3 (`StepMergedNeverBack`) refuses the plant: it sends back a task whose
passed head is on main. -/
theorem outside_sent_back : ¬ MergedNeverBack.StepMergedNeverBack ownPullOnly := by
  intro h
  have hn := (h outsideAt3 (NewBackward 200 testerBack) outside_contract).1
  revert hn
  decide +kernel

/-- info: 'Workflow.Faults.S6OnMainMovesBack.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6OnMainMovesBack.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6OnMainMovesBack.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.S6OnMainMovesBack.outside_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outside_fires
/--
info: 'Workflow.Faults.S6OnMainMovesBack.outside_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outside_control
/--
info: 'Workflow.Faults.S6OnMainMovesBack.outside_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outside_refutes
/--
info: 'Workflow.Faults.S6OnMainMovesBack.outside_sent_back' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outside_sent_back

end Workflow.Faults.S6OnMainMovesBack
