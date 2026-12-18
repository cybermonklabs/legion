import Cores.Workflow.Faults.HoldAgentChildren

/-!
# HoldLinger: the lingering tree (hold 1)

Today's rule (`State.lingers`, `Types.lean:372`; `Step.lean:452`, `:583-584`, `:700`, `:782`, `:833`, `:854`, `:879`,
`:904` at `324e7d84`; loaded at `corerun/workflowcore/load.go:69`): while the tree lingers after it left the workflow,
every pass of the settle but the run end stops, the hand-on starts nothing, a pull request moves nothing and a report
is refused (`TREE_LINGERING`). INFRA-3570 R41 ("Do not ... keep a closed parent for 72 hours") deletes it; LEGION's
decision of 2026-12-17 22:45Z.

`plant` is today's step of a lingering tree (`TreeToday.lingers`). `s0`: `w` waits for the agent `ann`, which no step
runs, in its held start of the current generation (a state the loader gives after the run that held `ann` ended, so it
meets the loader's contract). The fact is a settle: the copy's hand-on starts `w` (`control`); the plant's hand-on
starts nothing, and `w` waits for a free agent, held with no reason the spec names, nor the exclusion (`refutes`).
-/

namespace Workflow.Faults.HoldLinger

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldAgentChildren

def plant : State → Event → State × List Effect := stepToday { lingers := true }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", tasks := [w0], lastEffect := 5,
    agentWaiters := [held] }

theorem s0_contract : HoldContract s0 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The control: the copy's fact starts `w` and leaves no obsolete hold. -/
theorem control : NoObsoleteHold (fact1 step s0 (NewSettle 100)) ∧
    ((fact1 step s0 (NewSettle 100)).tasks.getD 0 default).wait = "" := by
  decide +kernel

/-- The plant leaves `w` waiting for its free agent, with no reason the spec names and not excluded. -/
theorem fires : ((fact1 plant s0 (NewSettle 100)).tasks.getD 0 default).wait = WaitAgent ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (NewSettle 100)) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldLinger.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldLinger.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldLinger
