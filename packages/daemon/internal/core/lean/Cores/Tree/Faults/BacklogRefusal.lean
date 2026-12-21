import Cores.Tree.Proofs

/-!
# BacklogRefusal: a hold of a parent with a child in work is refused

Today's parent rule refuses a person's move of a parent to a held status while a child of it is in
the workflow (design row 35, `parent_status_rule.go:49-52`). `apply` here is the model's `apply`
with that refusal in front. `refutes` shows that `HoldAccepted` (transition 4) does not hold of
it: the hold of issue 1, whose child 2 is in progress, is refused.
-/

namespace Tree.Faults.BacklogRefusal

def apply (s : State) : Event → Option State
  | .setStatus i st =>
    if st.held = true ∧ ∃ d, d ∈ keys s ∧ (parentOf s d = some i ∧ Working s d) then none
    else Tree.apply s (.setStatus i st)
  | e => Tree.apply s e

def witness : State :=
  ⟨[(1, ⟨.todo, none, true, 1, 0⟩), (2, ⟨.inProgress, some 1, true, 1, 1⟩)], [1], [1]⟩

theorem refutes : ¬ HoldAccepted apply := by
  intro h
  obtain ⟨s', hs', -⟩ := h witness 1 .backlog (by decide) rfl
  have : apply witness (.setStatus 1 .backlog) = none := by decide
  rw [this] at hs'
  exact nomatch hs'

/-- info: 'Tree.Faults.BacklogRefusal.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.BacklogRefusal
