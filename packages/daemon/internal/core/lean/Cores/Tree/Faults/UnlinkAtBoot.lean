import Cores.Tree.Proofs

/-!
# UnlinkAtBoot: the start-up fix removes the link of each open child of a closed parent

Today's boot fix unlinks each open child from its closed parent (design row 35,
`parent_status_fix.go:3-10`). `repair` here does that in place of the reopen. `refutes` shows
that `RepairKeepsLinks` does not hold of it: open issue 2 loses its link to closed issue 1.
-/

namespace Tree.Faults.UnlinkAtBoot

def repair (s : State) : State :=
  modify s fun j y => match y.parent with
    | some p => if Open s j ∧ Closed s p then { y with parent := none } else y
    | none => y

def witness : State :=
  ⟨[(1, ⟨.done, none, true, 1, 0⟩), (2, ⟨.todo, some 1, true, 1, 1⟩)], [1], [1]⟩

theorem refutes : ¬ RepairKeepsLinks repair := by
  intro h
  have h2 := h witness 2
  have : parentOf (repair witness) 2 = none := by decide
  rw [this] at h2
  exact nomatch h2

/-- info: 'Tree.Faults.UnlinkAtBoot.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes

end Tree.Faults.UnlinkAtBoot
