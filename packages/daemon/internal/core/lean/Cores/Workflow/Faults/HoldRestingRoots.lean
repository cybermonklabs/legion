import Cores.Workflow.Faults.HoldRetroChildren

/-! # A retro held for a resting root

INFRA-3570 R37 removes the design gate and its hold of a retro for a root resting on approval. -/
namespace Workflow.Faults.HoldRestingRoots
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

def plant : State → Event → State × List Effect := stepToday { resting := ["LEG-3"] }

/-- The copy enters the retro without an obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) :=
  ⟨HoldRetroChildren.control.1, HoldRetroChildren.control.2.1⟩

/-- The plant holds the retro for the resting root. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldRestingRoots.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldRestingRoots.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldRestingRoots
