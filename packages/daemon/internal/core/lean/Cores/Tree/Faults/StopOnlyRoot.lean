import Cores.Tree.Proofs

/-!
# StopOnlyRoot: the engine stops the held issue and not what is below it

On the agents branch a hold stops only the root (design row 31). `engine` here reads rule 2 again
at each changed row alone, not below it. `refutes` shows that `EngineRunsRule2` does not hold of
it: after the hold of issue 1, its child 2 stays in the engine's set.
-/

namespace Tree.Faults.StopOnlyRoot

def engineStep (s' : State) (rows : List Id) (E : Id → Bool) (d : Id) : Bool :=
  if d ∈ rows then decide (Runnable s' d) else E d

def engine (s : State) (e : Event) (E : Id → Bool) : Id → Bool :=
  engineStep (step s e) (touched s e) E

def witness : State :=
  ⟨[(1, ⟨.todo, none, true, 1, 1⟩), (2, ⟨.inProgress, some 1, true, 1, 1⟩)], [1]⟩

theorem refutes : ¬ EngineRunsRule2 engine := by
  intro h
  have h2 := h witness (.setStatus 1 .backlog) (runnableSet witness) (fun d => by simp [runnableSet]) 2
  have kept : engine witness (.setStatus 1 .backlog) (runnableSet witness) 2 = true := by decide
  have stopped : ¬ Runnable (step witness (.setStatus 1 .backlog)) 2 := by decide
  exact stopped (h2.mp kept)

/-- info: 'Tree.Faults.StopOnlyRoot.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Tree.Faults.StopOnlyRoot
