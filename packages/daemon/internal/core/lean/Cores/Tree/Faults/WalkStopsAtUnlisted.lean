import Cores.Tree.Proofs

/-!
# WalkStopsAtUnlisted: the reopen walk stops at the first issue of an unlisted project

The other reading of the reopen walk under listed projects: it reopens closed issues of listed
projects above the reopened one only up to the first issue of an unlisted project. `apply` here is
the model's `apply` with that walk. `refutes` shows that `KeepsRule1` does not hold of it: rule 1
counts every open issue below a closed issue of a listed project, through issues of any project,
so the walk must pass over the unlisted issue. Reopening issue 15 leaves closed issue 13 of a
listed project above it, through closed issue 14 of an unlisted project.
-/

namespace Tree.Faults.WalkStopsAtUnlisted

/-- The issues above `i` up to its first issue of an unlisted project. -/
def walkListed (s : State) (i : Id) : List Id :=
  (up s (fuel s) i).takeWhile fun j => decide (Listed s j)

def reopenWrite (s : State) (i : Id) (st : Status) : Id → Issue → Issue := fun j y =>
  if j = i then { y with status := st }
  else if j ∈ walkListed s i ∧ RuleClosed s j then reopen y else y

def apply (s : State) : Event → Option State
  | .setStatus i st =>
    if Closed s i ∧ st ≠ .done then some (modify s (reopenWrite s i st))
    else Tree.apply s (.setStatus i st)
  | e => Tree.apply s e

def witness : State :=
  ⟨[(13, ⟨.done, none, true, 1, 0⟩), (14, ⟨.done, some 13, true, 2, 0⟩),
    (15, ⟨.done, some 14, true, 1, 0⟩)], [1]⟩

theorem refutes : ¬ KeepsRule1 apply := by
  intro h
  have kept := h witness (.setStatus 15 .todo) (by decide) (by decide)
  have broken : ¬ Rule1 ((apply witness (.setStatus 15 .todo)).getD witness) := by decide
  exact broken kept

/-- info: 'Tree.Faults.WalkStopsAtUnlisted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.WalkStopsAtUnlisted
