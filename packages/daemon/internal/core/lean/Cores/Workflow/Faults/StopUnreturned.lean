import Cores.Workflow.Faults.HoldsToday
import Cores.Workflow.Witnesses.NoFailedInputs

/-!
# A failed step stopped instead of returned

R7 requires a failure with no named return and no earlier implementation step to run its own step again. The
`stopUnreturned` producer instead stops that task with `StopUnreturned`, a cause outside the loader's contract.
The copy's `returnPlace` falls back to the task's place, and `returnWork` enters it again; the fixture is the
one used by `Witnesses.NoFailedInputs.own_step_runs_again`.
-/

namespace Workflow.Faults.StopUnreturned

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Witnesses.DoneInputs
open Workflow.Witnesses.NoFailedInputs

def stopsUnreturned (s : State) (r : Report) : Bool :=
  r.verdict == VerdictFail && r.returnTo == 0 && returnTarget (taskIn s r.task) == 0

/-- The copy's step, except that an unreturned failure stops its task. -/
def plant (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if e.kind == EventReport && stopsUnreturned s e.report then
    ({ out.1 with
        tasks := out.1.tasks.map fun t =>
          if t.id == e.report.task then { t with state := TaskHeld, stopCause := StopUnreturned, wait := "" } else t },
      out.2)
  else out

theorem integration_contract : HoldContract integration := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The report is not excluded by the foreign-row condition. -/
theorem not_foreign : ¬ ForeignRow integration tEvent := by decide +kernel

/-- The copy returns the failure to its own place and leaves no obsolete hold. -/
theorem control : stopsUnreturned integration tEvent.report = true ∧
    returnPlace (taskIn integration "t") tEvent.report.returnTo = 1 ∧
    (taskIn (fact1 step integration tEvent) "t").state = TaskRunning ∧
    (taskIn (fact1 step integration tEvent) "t").«at» = 1 ∧
    (taskIn (fact1 step integration tEvent) "t").pass = 1 ∧
    NoObsoleteHold (fact1 step integration tEvent) := by
  decide +kernel

/-- The planted stop has no reason even with the settle exclusion. -/
theorem fires : (taskIn (fact1 plant integration tEvent) "t").state = TaskHeld ∧
    (taskIn (fact1 plant integration tEvent) "t").stopCause = StopUnreturned ∧
    ¬ NoObsoleteHoldExcept (fact1 plant integration tEvent) := by
  decide +kernel

theorem refutes : ¬ FactKeepsBut ForeignRow NoObsoleteHoldExcept plant :=
  refutes_of integration_contract (by decide) not_foreign (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2.2

/-- info: 'Workflow.Faults.StopUnreturned.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StopUnreturned.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.StopUnreturned.not_foreign' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_foreign
/-- info: 'Workflow.Faults.StopUnreturned.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StopUnreturned
