import Cores.Workflow.Faults.HoldsToday
import Cores.Workflow.Witnesses.NoFailedInputs

/-!
# StopUnreturned: a failed step with no step to return to is stopped instead of run again

Today's Go stops it (`workflow/plan_stop.go:225`, `stopUnreturned`, at `23c0f740`): a step that failed, whose report
names no step to return to and that has no implementation step before it, is written `held`, and the loader reads that
as `TaskHeld` (`corerun/workflowcore/line.go`, `line.state`). R7 (spec line 72) refuses it: "Where its report names
none and no implementation step comes before it, the step runs again itself, as one return." LEGION's decision of
2026-12-18 15:01Z keeps `TaskHeld` for the owner's stop and the lost role's only, so this third producer goes.

The copy already runs the step again, by LEGION's decision of 2026-12-16 11:25Z: `returnPlace` falls to the failing
step's own place where the report names none and `returnTarget` finds no implementation step before it
(`Rows/ReturnRule.returnTarget_spec`, `Proofs.n3_failed_report_runs_its_step_again`), which
`Witnesses/NoFailedInputs.own_step_runs_again` runs on `integration`: `t`'s one step, its tester, fails, and `t` stays
running at place 1 with its start owed and its pass raised. So the copy needs no rule change; this module plants
today's stop on that same state.

`plant` is the copy's step, but that a report which today's Go would stop (`stopsUnreturned`: the report failed, names
no step to return to, and its task has no implementation step before the failing one) leaves its task held with the
cause `StopUnreturned`. `fires` shows the plant leaves `t` held with a cause the contract does not allow, so no reason
the spec names holds it, and `refutes` refutes the guarantee. `control` is the copy on the same fact: `t` runs again
at its own place, and the fact leaves no obsolete hold.
-/

namespace Workflow.Faults.StopUnreturned

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Witnesses.DoneInputs
open Workflow.Witnesses.NoFailedInputs

/-- Today's `stopUnreturned` case: the report failed, names no step to return to, and its task has no implementation
step before the failing one. -/
def stopsUnreturned (s : State) (r : Report) : Bool :=
  r.verdict == VerdictFail && r.returnTo == 0 && returnTarget (taskIn s r.task) == 0

/-- The copy's step, but that such a report stops its task instead of returning it. -/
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

/-- The control: the copy runs `t`'s step again, as R7 says, and the fact leaves no obsolete hold. -/
theorem control : (taskIn (fact1 step integration tEvent) "t").state = TaskRunning ∧
    (taskIn (fact1 step integration tEvent) "t").«at» = 1 ∧
    NoObsoleteHold (fact1 step integration tEvent) := by
  decide +kernel

/-- The plant leaves `t` held, with a cause no reason the spec names covers. -/
theorem fires : (taskIn (fact1 plant integration tEvent) "t").state = TaskHeld ∧
    (taskIn (fact1 plant integration tEvent) "t").stopCause = StopUnreturned ∧
    ¬ NoObsoleteHoldExcept (fact1 plant integration tEvent) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of integration_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    fires.2.2

/-- info: 'Workflow.Faults.StopUnreturned.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.StopUnreturned.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StopUnreturned
