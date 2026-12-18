import Cores.Workflow.Faults.HoldRetroChildren

/-!
# HoldRestingRoots: the retro held while a root rests on the issue's approval (hold 3)

Today's rule (`retroHoldOf`'s second case, `Tree.lean:113-115` and `:196` at `324e7d84`, loaded at
`corerun/workflowcore/load.go:333`): "The design-gate step of each rests on an approval of" the issue, so a task that
reaches its retro while such a root is still in the workflow stands `held_for_children`. INFRA-3570 R5 ("No design
gate opens before that, because R37 removes the gate") and R37 delete it; LEGION's decision of 2026-12-17 22:45Z.

`plant` is today's step with a root resting on the issue (`TreeToday.resting`) and no issue beneath. On
`HoldRetroChildren.s0` the fact of `t`'s pull request holds `t` at its retro with no reason the spec names (`refutes`);
the copy enters the retro (`HoldRetroChildren.control`, restated here as `control`).
-/

namespace Workflow.Faults.HoldRestingRoots

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

def plant : State → Event → State × List Effect := stepToday { resting := ["LEG-3"] }

/-- The control: the copy's fact from `s0` leaves no obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) :=
  ⟨HoldRetroChildren.control.1, HoldRetroChildren.control.2.1⟩

/-- The plant holds `t` for the resting root with no reason the spec names. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldRestingRoots.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldRestingRoots.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldRestingRoots
