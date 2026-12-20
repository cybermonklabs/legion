import Cores.Workflow.Faults.HoldsToday

/-! # A retro held for a child

INFRA-3570 R29 and R13 remove the hold while an issue is beneath the task. The pull request event moves the
implemented task into its retro; the plant holds it instead. -/

namespace Workflow.Faults.HoldRetroChildren
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { beneath := ["LEG-2"] }
def t0 : Task :=
  { (default : Task) with id := "t", line := [implStep, retroStep], «at» := 1, state := TaskRunning }
def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", pullRequest := openPull,
    tasks := [t0], runs := [implRun "t"], rows := [implRow "t"] }

theorem s0_contract : HoldContract s0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The copy enters the retro and leaves no obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).state = TaskRunning ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).«at» = 2 := by
  decide +kernel

/-- The plant holds the retro with no reason or excluded unsettled work. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2

/-- The same retro hold when Dispatch still shows an open child. -/
def childOpenPlant : State → Event → State × List Effect := stepToday { openChildren := ["LEG-5"] }

/-- The retro is held by the open-child branch, not by the phase-start hold. -/
theorem fires_child_open :
    ((fact1 childOpenPlant s0 (pullAt "t")).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 childOpenPlant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes_child_open : ¬ FactKeepsNoObsoleteHoldExcept childOpenPlant :=
  refutes_of s0_contract (by decide) (by decide +kernel) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires_child_open.2

/-- info: 'Workflow.Faults.HoldRetroChildren.fires_child_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_child_open
/-- info: 'Workflow.Faults.HoldRetroChildren.refutes_child_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_child_open

/-- info: 'Workflow.Faults.HoldRetroChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldRetroChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldRetroChildren
