import Cores.Workflow.LegacyWaits

/-!
# The boot's adoption of the legacy waits: table cases

Kernel-checked runs of the copy's `step` from states the release before #10082 left: running tasks that wait for their
agent with no held start (`Wait = agent`, no waiter, as the loader gives them). Each case boots
(`NewAdoptLegacyAgentWaits`), then feeds the facts that free the agent.

- `free`: one legacy wait, its agent free: the boot holds its start; the agent-available fact releases it.
- `busy`: one legacy wait, its agent busy with task `x`: the boot holds its start; a fact while `x` runs releases
  nothing; `x`'s pass ends its run, and the next fact releases it.
- `two`: two legacy waits on one agent: the boot holds both in task order; the first fact releases the first; a second
  fact releases nothing while the first holds the agent.
- `held`: a task already with its held start (the state the boot left): a second boot changes nothing.
- `retro`: a retro's legacy wait the loader reads at place 0, at no step of its line: the boot clears its wait and holds
  nothing, so the task stands unstarted.
-/

namespace Workflow.LegacyWaitsTable

open Workflow Workflow.LegacyWaits

def testerStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/k", agent := "k", type := TypeTesting }
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/i", agent := "i",
                              implements := true, type := TypeImplementation }

/-- Task `x` at its tester's step, whose agent `k` it holds. -/
def x : Task := { (default : Task) with id := "x", line := [testerStep], «at» := 1, state := TaskRunning }
/-- A legacy wait for `k` at the same step of another task. -/
def y : Task := { x with id := "y", wait := WaitAgent }
def w : Task := { x with id := "w", wait := WaitAgent }
/-- A retro's legacy wait the loader reads at place 0 (`corerun/workflowcore/line.go:76-90`). -/
def r : Task :=
  { (default : Task) with id := "r", line := [implStep], «at» := 0, state := TaskRunning, wait := WaitAgent }

def xRun : Run :=
  { (default : Run) with task := "x", place := 1, role := Tester, claim := "LEG-7/k", entry := 1, given := true }

def xOcc : AgentOccupant := { task := "x", place := 1, agent := "k", claimAgent := "LEG-7/k", childrenHeld := false }

def base (tasks : List Task) (occ : List AgentOccupant) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 3, owner := "LEG-7/architect", tasks, runs := [xRun],
    runningAgentsKnown := true, runningAgents := occ, lastEffect := 40 }

def free : State := base [{ x with state := TaskDone }, y] []
def busy : State := base [x, y] [xOcc]
def two : State := base [{ x with state := TaskDone }, w, y] []
def retro : State := base [{ x with state := TaskDone }, r] []

def boot : Event := NewAdoptLegacyAgentWaits 500
def avail : Event := NewAgentAvailable 600 3

/-- `x`'s tester passes, which ends its run and frees `k`. -/
def xPass : Report :=
  { (default : Report) with
    key := "x-tested", claim := "LEG-7/k", role := Tester, task := "x", generation := 3, serving := 3, entry := 1,
    commit := "hx", verdict := VerdictPass, summary := "tested", body := "{}", write := WriteWritten,
    record := "rec-x", version := 1, session := "s" }

/-- Each effect's kind, its subject (owed task, opened, closed or withdrawn obligation) and its outcome. -/
def kinds (r : State × List Effect) : List (String × String × String) :=
  r.2.map fun f => (f.kind, f.owe.task ++ f.open.subject ++ f.close.subject ++ f.moot.subject,
    f.close.outcome ++ f.moot.by_)

/-- The held starts: task, place and episode. -/
def waits (s : State) : List (String × Int64 × Core.EffectID) := s.agentWaiters.map fun w => (w.task, w.place, w.episode)

/-- Each task's id, state and wait. -/
def taskWaits (s : State) : List (String × String × String) := s.tasks.map fun t => (t.id, t.state, t.wait)

def held : List (String × String × String) :=
  [("await_agent", "y", ""), ("open", "LEG-7/y/1/tester/agent-wait", "")]
def released : List (String × String × String) :=
  [("close", "LEG-7/y/1/tester/agent-wait", "started"), ("owe_task", "y", ""), ("open", "LEG-7/y/1/tester/2", "")]

/-- One legacy wait, its agent free: held at the boot, released by the agent-available fact. -/
theorem free_case :
    ¬ Backed free ∧ kinds (step free boot) = held ∧ waits (step free boot).1 = [("y", 1, 41)] ∧
      Backed (step free boot).1 ∧ kinds (step (step free boot).1 avail) = released := by
  decide +kernel

/-- One legacy wait, its agent busy with `x`: held at the boot, not released while `x` runs, released after `x`'s
pass ends its run. -/
theorem busy_case :
    kinds (step busy boot) = held ∧ Backed (step busy boot).1 ∧ kinds (step (step busy boot).1 avail) = [] ∧
      kinds (step (step busy boot).1 (NewReport 550 xPass)) = [("notice", "", ""), ("end_step", "", "")] ∧
      waits (step (step busy boot).1 (NewReport 550 xPass)).1 = [("y", 1, 41)] ∧
      kinds (step (step (step busy boot).1 (NewReport 550 xPass)).1 avail) = released := by
  decide +kernel

/-- Two legacy waits on one agent: held in task order, released one at a time. -/
theorem two_case :
    kinds (step two boot) =
        [("await_agent", "w", ""), ("open", "LEG-7/w/1/tester/agent-wait", ""), ("await_agent", "y", ""),
          ("open", "LEG-7/y/1/tester/agent-wait", "")] ∧
      waits (step two boot).1 = [("w", 1, 41), ("y", 1, 43)] ∧ Backed (step two boot).1 ∧
      kinds (step (step two boot).1 avail) =
        [("close", "LEG-7/w/1/tester/agent-wait", "started"), ("owe_task", "w", ""),
          ("open", "LEG-7/w/1/tester/2", "")] ∧
      waits (step (step two boot).1 avail).1 = [("y", 1, 43)] ∧
      kinds (step (step (step two boot).1 avail).1 (NewAgentAvailable 610 3)) = [] := by
  decide +kernel

/-- A task already with its held start: a second boot changes nothing. -/
theorem held_case :
    (step (step free boot).1 (NewAdoptLegacyAgentWaits 700)).2 = [] ∧
      waits (step (step free boot).1 (NewAdoptLegacyAgentWaits 700)).1 = waits (step free boot).1 ∧
      taskWaits (step (step free boot).1 (NewAdoptLegacyAgentWaits 700)).1 = taskWaits (step free boot).1 := by
  decide +kernel

/-- A retro's legacy wait at place 0: the boot clears its wait and holds nothing; the state is backed. -/
theorem retro_case :
    ¬ Backed retro ∧ (step retro boot).2 = [] ∧ waits (step retro boot).1 = [] ∧
      taskWaits (step retro boot).1 = [("x", "done", ""), ("r", "running", "")] ∧ Backed (step retro boot).1 := by
  decide +kernel

/-- info: 'Workflow.LegacyWaitsTable.free_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_case
/-- info: 'Workflow.LegacyWaitsTable.busy_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms busy_case
/-- info: 'Workflow.LegacyWaitsTable.two_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_case
/-- info: 'Workflow.LegacyWaitsTable.held_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_case
/-- info: 'Workflow.LegacyWaitsTable.retro_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_case

end Workflow.LegacyWaitsTable
