import Cores.Workflow.Faults.HoldsToday

/-!
# HoldAgentChildren: a held start held by children (hold 5)

Today's rule (`agentWaitReady`, `Step.lean:163-164` and `:173` at `324e7d84`, with `Task.agentHeldByChildren`,
`Types.lean:223`, and `AgentWaiter.childrenHeld`, both loaded from `record.StartHeldByChildren`,
`corerun/workflowcore/load.go:95` and `:106`): a held start whose task's start the loader marks held by children is
never ready, even where its agent is free. INFRA-3570 R29 deletes it; LEGION's decision of 2026-12-17 22:45Z.

`plant` is today's step with `w`'s start marked held by children (`TreeToday.childrenHeld`). `s0`: `w` waits for the
agent `ann`, which `b`'s implementation step runs (R6, a held start with its reason); `b` is implemented at `h1`, its
pull request open at `h1`, and its implementation is its last step. The fact is that pull request's event: `b` is done
and frees `ann`, and the copy's hand-on starts `w` (`control`); the plant leaves `w` waiting for an agent that no step
runs, with no reason the spec names (`refutes`).
-/

namespace Workflow.Faults.HoldAgentChildren

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { childrenHeld := ["w"] }

def b0 : Task := { (default : Task) with id := "b", line := [implStep], «at» := 1, state := TaskRunning }

def w0 : Task :=
  { (default : Task) with id := "w", line := [implStep], «at» := 1, state := TaskRunning, wait := WaitAgent }

/-- `w`'s held start of `ann`, the core's own (episode 5), of generation 1. -/
def held : AgentWaiter :=
  { generation := 1, task := "w", place := 1, role := Implementer, claim := "LEG-1/implementer", agent := "ann",
    claimAgent := "LEG-1/implementer", since := 10, episode := 5,
    start := { (default : Owe) with
      claim := "LEG-1/implementer", role := Implementer, task := "w", place := 1, phase := Implementing } }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", pullRequest := openPull,
    tasks := [b0, w0], runs := [implRun "b"], rows := [implRow "b"], lastEffect := 5, agentWaiters := [held] }

theorem s0_contract : HoldContract s0 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The control: in `s0`, `w` is held with its reason (`b` runs `ann`); the copy's fact makes `b` done and starts `w`,
and leaves no obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "b")) ∧
    ((fact1 step s0 (pullAt "b")).tasks.getD 1 default).wait = "" ∧
    ((fact1 step s0 (pullAt "b")).tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- The plant leaves `w` waiting while no step runs `ann`, with no reason the spec names. -/
theorem fires : ((fact1 plant s0 (pullAt "b")).tasks.getD 1 default).wait = WaitAgent ∧
    ((fact1 plant s0 (pullAt "b")).tasks.getD 0 default).state = TaskDone ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "b")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2.2

/-- info: 'Workflow.Faults.HoldAgentChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldAgentChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldAgentChildren
