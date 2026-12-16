import Cores.Tree.Proofs

/-!
# AnyUnlabelledStops: any unlabelled issue above stops the work, whatever its project

The old reading of rule 2. LEGION changed it (00:01Z): an issue's label is read only when its
project is one the deployment runs, so a Legion root under an epic of a project Legion does not run
(a SAMI-1 epic) keeps running. `runnableOld` here is rule 2 with the label read in every project.
`refutes` shows that `LabelUnread` does not hold of it, on that case: epic 50 of project 3, which
the deployment does not run, carries no label, and Legion root 51 of project 1 is below it. Under
the old reading 51 runs only once someone labels the epic.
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

/-- info: 'Tree.Faults.AnyUnlabelledStops.refutes' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.AnyUnlabelledStops
