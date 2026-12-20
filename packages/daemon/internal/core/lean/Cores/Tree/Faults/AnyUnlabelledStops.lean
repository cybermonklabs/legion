import Cores.Tree.Proofs

/-!
# AnyUnlabelledStops: any unlabelled issue above stops the work, whatever its project

The earlier reading of rule 2. LEGION changed it (00:01Z): an issue's label is read only when its
project is one the deployment runs, so a Legion root under an epic of a project Legion does not run
(a SAMI-1 epic) keeps running. `blocksOld` and `runnableOld` here read the label in every project.
On that case (epic 50 of project 3, which the deployment does not run, carries no label, and Legion
root 51 of project 1 is below it) `refutes` shows that `LabelUnread` does not hold of the old
reading, and `refutes_stop_rule` that `UnrunStopsOnlyWhenHeld` does not: the unheld epic stops 51.
`refutes_strict` shows the opposite reading, where every issue of an unrun project stops what is
below it, fails `UnrunStopsOnlyWhenHeld` too. That reading never reads an unrun issue's label
either, so `LabelUnread` alone does not rule it out; `UnrunStopsOnlyWhenHeld` does.
-/

namespace Tree.Faults.AnyUnlabelledStops

def blocksOld (s : State) (a : Id) : Bool :=
  match get s a with
  | some x => x.status.held || !x.label
  | none => false

def runnableOld (s : State) (d : Id) : Prop :=
  workingB s d = true ∧ blocksOld s d = false ∧ ∀ a, a ∈ up s (fuel s) d → blocksOld s a = false

instance (s : State) (d : Id) : Decidable (runnableOld s d) :=
  inferInstanceAs (Decidable
    (workingB s d = true ∧ blocksOld s d = false ∧ ∀ a, a ∈ up s (fuel s) d → blocksOld s a = false))

/-- The strict reading: every issue of a project the deployment does not run stops what is below. -/
def blocksStrict (s : State) (a : Id) : Bool :=
  match get s a with
  | some x => x.status.held || !(s.runs.contains x.project) || !x.label
  | none => false

def epic : Issue := ⟨.todo, none, false, 3, 0⟩

/-- The SAMI-1 epic case: projects 1 listed and run, project 3 neither. -/
def witness : State := ⟨[(50, epic), (51, ⟨.todo, some 50, true, 1, 1⟩)], [1], [1]⟩

/-- The model keeps the Legion root running under the unlabelled epic. -/
theorem model_runs_root : Runnable witness 51 ∧ Slot witness 51 := by decide

theorem refutes : ¬ LabelUnread runnableOld := by
  intro h
  have same := h witness 50 true 51 epic (by decide) (by decide)
  have labelled : runnableOld (modify witness (at_ 50 ({ · with label := true }))) 51 := by decide
  have unlabelled : ¬ runnableOld witness 51 := by decide
  exact unlabelled (same.mp labelled)

theorem refutes_stop_rule : ¬ UnrunStopsOnlyWhenHeld (fun s a => blocksOld s a = true) := by
  intro h
  have held := (h witness 50 epic (by decide) (by decide)).mp (by decide)
  exact absurd held (by decide)

theorem refutes_strict : ¬ UnrunStopsOnlyWhenHeld (fun s a => blocksStrict s a = true) := by
  intro h
  have held := (h witness 50 epic (by decide) (by decide)).mp (by decide)
  exact absurd held (by decide)

/-- info: 'Tree.Faults.AnyUnlabelledStops.refutes' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Tree.Faults.AnyUnlabelledStops.refutes_stop_rule' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_stop_rule
/-- info: 'Tree.Faults.AnyUnlabelledStops.refutes_strict' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_strict

end Tree.Faults.AnyUnlabelledStops
