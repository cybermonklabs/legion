import Cores.Tree.Proofs

/-!
# UnlistedParentAccepted: a create under a closed parent of an unlisted project is never refused

The literal reading of "a relationship whose parent is in an unlisted project is outside the rule":
the create of an open issue is refused only when its parent itself is a closed issue of a listed
project. `apply` here is the model's `apply` with that check. `refutes` shows that `KeepsRule1`
does not hold of it: an open issue created under closed issue 14 of an unlisted project lands
below closed issue 13 of a listed project. The model's check looks at every issue at or above the
parent (`ClosedAtOrAbove`), and so does the move's.
-/

namespace Tree.Faults.UnlistedParentAccepted

def apply (s : State) : Event → Option State
  | .create i x =>
    if (get s i).isSome ∨ Named s i then none
    else match x.parent with
      | none => some (insert s i x)
      | some p =>
        if (get s p).isNone ∨ (x.status ≠ .done ∧ RuleClosed s p) then none else some (insert s i x)
  | e => Tree.apply s e

def witness : State :=
  ⟨[(13, ⟨.done, none, true, 1, 0⟩), (14, ⟨.done, some 13, true, 2, 0⟩)], [1], [1, 2]⟩

theorem refutes : ¬ KeepsRule1 apply := by
  intro h
  let e := Event.create 16 ⟨.todo, some 14, true, 2, 1⟩
  have kept := h witness e (by decide)
  have broken : ¬ Rule1 ((apply witness e).getD witness) := by decide
  exact broken kept

/-- info: 'Tree.Faults.UnlistedParentAccepted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.UnlistedParentAccepted
