import Cores.Tree.Proofs

/-!
# ReopenKeepsPlan: a person's reopen keeps the reopened issue's old plan

LEGION decided (20:06Z) that any reopen of a closed issue restarts it with a plan of no tasks, so
no stale step, agent or slot comes back. `apply` here is the model's `apply` with a reopen that
clears the steps of the closed ancestors it reopens but keeps the reopened issue's own. `refutes`
shows that `ReopenStartsEmpty` does not hold of it, by the trace a reviewer found: a parent with
two open steps gets a closed child, is closed, and is then reopened directly; it comes back with
both steps, and with them an agent and a slot.
-/

namespace Tree.Faults.ReopenKeepsPlan

def reopenWrite (s : State) (i : Id) (st : Status) : Id → Issue → Issue := fun j y =>
  if j = i then { y with status := st }
  else if Anc s i j ∧ RuleClosed s j then reopen y else y

def apply (s : State) : Event → Option State
  | .setStatus i st =>
    if Closed s i ∧ st ≠ .done then some (modify s (reopenWrite s i st))
    else Tree.apply s (.setStatus i st)
  | e => Tree.apply s e

/-- The trace up to the reopen, through the model's own writes. -/
def witness : State :=
  run ⟨[], [1], [1]⟩ [.create 1 ⟨.todo, none, true, 1, 2⟩, .create 2 ⟨.done, some 1, true, 1, 0⟩,
    .setStatus 1 .done]

theorem witness_closed : Closed witness 1 ∧ stepsOf witness 1 = 2 ∧ Rule1 witness := by decide

/-- With the faulted reopen, issue 1 comes back with an agent and a slot. -/
theorem stale_agent : Agent ((apply witness (.setStatus 1 .inProgress)).getD witness) 1 0 ∧
    Slot ((apply witness (.setStatus 1 .inProgress)).getD witness) 1 := by decide

theorem refutes : ¬ ReopenStartsEmpty apply := by
  intro h
  have empty := h witness 1 .inProgress (by decide) (by decide) 1 (by decide)
  have stale : stepsOf ((apply witness (.setStatus 1 .inProgress)).getD witness) 1 = 2 := by decide
  rw [stale] at empty
  exact nomatch empty

/-- info: 'Tree.Faults.ReopenKeepsPlan.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.ReopenKeepsPlan
