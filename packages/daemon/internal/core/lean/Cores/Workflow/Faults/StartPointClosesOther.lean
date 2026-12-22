import Cores.Workflow.C5

/-!
# StartPointClosesOther: a held start's work point starts every free held start

`step` here is the copy's `step` with one change: the work point of a held start reconciles and starts
the issue's held starts as an agent-available fact would, without checking that a start is the one
the point names. `refutes` shows that `WorkPointClosesNothing` does not hold of it: the work point of
episode 7 closes task `a`'s held start (episode 1), whose agent is free. The copy answers the same
work point with nothing (`unchanged`).
-/

namespace Workflow.Faults.StartPointClosesOther

open C5Witness

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation none
  else Workflow.step s e

/-- The work point of a held start that `freed` does not hold. -/
def otherPoint : Event := NewWorkPoint 300 "start" (startSubject "L-7" "c" 2 Implementer) 7

theorem unchanged : Workflow.step freed otherPoint = (freed, []) := by
  decide +kernel

theorem refutes : ¬ WorkPointClosesNothing step := by
  intro h
  have hm : (step freed otherPoint).2.getD 0 default ∈ (step freed otherPoint).2 := by decide +kernel
  obtain ⟨-, hep, -, -⟩ := (h freed otherPoint rfl).2 _ hm (by decide +kernel)
  exact absurd hep (by decide +kernel)

/-- info: 'Workflow.Faults.StartPointClosesOther.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.StartPointClosesOther.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StartPointClosesOther
