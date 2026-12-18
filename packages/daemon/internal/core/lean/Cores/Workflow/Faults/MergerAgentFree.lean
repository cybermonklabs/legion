import Cores.Workflow.Step

/-!
# MergerAgentFree: a merge waits for its merger's agent, as any step waits for its agent

LEGION's rule of 2026-12-18, agreed 03:02Z as one rule with no special case for a merge: a merging task's entry asks
its merger's agent before it starts the merger, and the merger's run occupies that agent while it runs. Before it,
`agentRunning`, `rememberRunningAgent` and `agentBusyUnder` all skipped a merging step, so a merge started while its
merger worked another task's step, and the merger's own run reserved nothing.

The guard on a task with no id stays, and is no merge rule: on a run with no plan rows the loader gives the core one
task whose id is "" (`corerun/workflowcore/load.go:200` at daemon-cutover 8ddf85a2), while the record lists that run's
merger among the running agents as task "default" (`record.RunningOf`, `record/record_running.go:116-124`; the
loader's `RunningAgents`, `load.go:99-107`). Without the guard, `agentRunning`, which skips only the task's own id
(`core/workflow/agent_wait.go:29-37`), would find the task's own merger and the task would wait for itself
(`no_plan_rows_starts`).

`busyCase`: `m` stands at its merge, whose merger's claim is the agent `shared`; `o` runs a step under `shared`
already, as the state's running agents say. `waits`: the copy's `agentBusyUnder` says the agent is busy, so `m`'s
entry waits for it. `refutes`: the planted rule, which skips a merge (`oldBusyUnder`), says free.
-/

namespace Workflow.Faults.MergerAgentFree

open Workflow

/-- `agentBusyUnder` as it read before LEGION's rule of 2026-12-18 03:02Z: a merge reserved no agent. -/
def oldBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (identity : AgentIdentity) : Bool :=
  if step.phase == Merging then false else agentBusyUnder s t step claim identity

def shared : String := "merger-agent"

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := shared }

/-- `m` at its merge, its merger's claim the agent `shared`; `o` runs a step under `shared`. -/
def busyCase : State :=
  { (default : State) with
    issue := "L-13", generation := 3, runningAgentsKnown := true
    runningAgents := [{ task := "o", place := 1, agent := shared, claimAgent := shared, childrenHeld := false }]
    tasks := [
      { (default : Task) with
        id := "m", «at» := 2, state := TaskRunning
        line := [{ (default : LineStep) with
                   phase := Implementing, role := Implementer, claim := "im", implements := true }, mergeStep] },
      { (default : Task) with
        id := "o", «at» := 1, state := TaskRunning
        line := [{ (default : LineStep) with
                   phase := Implementing, role := Implementer, claim := shared, implements := true }] }] }

/-- The statement over a busy rule: at `busyCase`, the merge of `m` waits for its merger's agent. -/
def MergeWaitsForItsAgent (busy : State → Task → LineStep → String → AgentIdentity → Bool) : Prop :=
  busy busyCase (busyCase.tasks.getD 0 default) mergeStep shared { planned := shared, claim := shared } = true

theorem waits : MergeWaitsForItsAgent agentBusyUnder := by
  unfold MergeWaitsForItsAgent
  decide +kernel

theorem refutes : ¬ MergeWaitsForItsAgent oldBusyUnder := by
  unfold MergeWaitsForItsAgent
  decide +kernel

/-- The control: the same state with no running agent under `shared` leaves the merge free, so the wait is the other
task's run, not the rule itself; and the merger's own run reserves its agent (`rememberRunningAgent` keeps an
occupant of `m` at its merge). -/
theorem control :
    agentBusyUnder { busyCase with runningAgents := [] } (busyCase.tasks.getD 0 default) mergeStep shared
        { planned := shared, claim := shared } = false ∧
    ((rememberRunningAgent { s := busyCase, effects := [], «at» := 0 } (busyCase.tasks.getD 0 default) mergeStep
      shared).s.runningAgents.any fun o => o.task == "m" && o.place == 2) = true := by
  decide +kernel

/-- A run with no plan rows: the core's one task has the id "", and the record lists its merger as the task
"default", so the task-identity guard keeps the task from waiting for its own merger. -/
def noPlanRows : State :=
  { (default : State) with
    issue := "L-14", generation := 3, runningAgentsKnown := true
    runningAgents := [{ task := "default", place := 1, agent := shared, claimAgent := shared, childrenHeld := false }]
    tasks := [{ (default : Task) with id := "", «at» := 1, state := TaskRunning, line := [mergeStep] }] }

theorem no_plan_rows_starts :
    agentBusyUnder noPlanRows (noPlanRows.tasks.getD 0 default) mergeStep shared
      { planned := shared, claim := shared } = false ∧
    agentRunning noPlanRows "" { planned := shared, claim := shared } = true := by
  decide +kernel

/-- info: 'Workflow.Faults.MergerAgentFree.waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waits
/-- info: 'Workflow.Faults.MergerAgentFree.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergerAgentFree.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergerAgentFree.no_plan_rows_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_plan_rows_starts

end Workflow.Faults.MergerAgentFree
