import Cores.Workflow.LegacyWaits

/-!
# Legacy waits for an agent, migrated at the deploy of #10082: table cases

Kernel-checked runs of the copy's `step` from loaded states after the migration (`LegacyWaits.Migrated`): each legacy
wait of the release before #10082 arrives as a held start of the migrated shape (`migratedWait`), and the facts that
free the agent release it. Beside each is the unconverted state the release left (`Wait = agent`, no waiter), which the
contract excludes.

- `free_case`: one migrated wait, its agent free: the agent-available fact releases it.
- `busy_case`: one migrated wait, its agent busy with task `x`: a fact while `x` runs releases nothing; `x`'s pass ends
  its run, and the next fact releases it.
- `two_case`: two migrated waits on one agent, in task order: the first fact releases the first; a second fact
  releases nothing while the first holds the agent.
- `kept_case`: no loop: the reconciling pass of an agent-available fact keeps the migrated start as it is.
- `retro_case`: a retro's wait at no step of its line, which the migration clears: the task stands unstarted, and the
  state meets the contract; held at place 0 instead, it does not.
- `retro_cleared_stuck` and `retro_held_released`: a finding on the migration's (B): a retro its line holds, cleared,
  is never moved and keeps its agent; held as (A) holds a step's wait, the agent-available fact releases it.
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

/-- The migration's write: the held starts `ws`, the subject's minted ids raised to `L`. -/
def migrate (s : State) (ws : List AgentWaiter) (L : Core.EffectID) : State := { s with agentWaiters := ws, lastEffect := L }

/-- The unconverted states the release before #10082 left. -/
def free : State := base [{ x with state := TaskDone }, y] []
def busy : State := base [x, y] [xOcc]
def two : State := base [{ x with state := TaskDone }, w, y] []
def retro : State := base [{ x with state := TaskDone }, r] []

/-- The same states as the loader gives them after the migration. -/
def freeM : State := migrate free [migratedWait free y 41 100] 41
def busyM : State := migrate busy [migratedWait busy y 41 100] 41
def twoM : State := migrate two [migratedWait two w 41 100, migratedWait two y 42 100] 42
def retroM : State := base [{ x with state := TaskDone }, { r with wait := "" }] []
/-- The retro's wait held at place 0 instead of cleared. -/
def retroHeld : State := migrate retro [migratedWait retro r 41 100] 41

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

def released : List (String × String × String) :=
  [("close", "LEG-7/y/1/tester/agent-wait", "started"), ("owe_task", "y", ""), ("open", "LEG-7/y/1/tester/2", "")]

/-- One migrated wait, its agent free: the contract holds, and the agent-available fact releases it; unconverted, the
state is excluded and not backed. -/
theorem free_case :
    ¬ Migrated free ∧ ¬ Backed free ∧ Migrated freeM ∧ Backed freeM ∧ kinds (step freeM avail) = released := by
  decide +kernel

/-- One migrated wait, its agent busy with `x`: not released while `x` runs, released after `x`'s pass ends its run. -/
theorem busy_case :
    ¬ Migrated busy ∧ Migrated busyM ∧ Backed busyM ∧ kinds (step busyM avail) = [] ∧
      kinds (step busyM (NewReport 550 xPass)) = [("notice", "", ""), ("end_step", "", "")] ∧
      waits (step busyM (NewReport 550 xPass)).1 = [("y", 1, 41)] ∧
      kinds (step (step busyM (NewReport 550 xPass)).1 avail) = released := by
  decide +kernel

/-- Two migrated waits on one agent, in task order: released one at a time. -/
theorem two_case :
    ¬ Migrated two ∧ Migrated twoM ∧ Backed twoM ∧
      kinds (step twoM avail) =
        [("close", "LEG-7/w/1/tester/agent-wait", "started"), ("owe_task", "w", ""),
          ("open", "LEG-7/w/1/tester/2", "")] ∧
      waits (step twoM avail).1 = [("y", 1, 42)] ∧
      kinds (step (step twoM avail).1 (NewAgentAvailable 610 3)) = [] := by
  decide +kernel

/-- No loop: the reconciling pass keeps the migrated start as it is, and moots nothing. -/
theorem kept_case :
    (reconciled freeM 600).s.agentWaiters = freeM.agentWaiters ∧ (reconciled freeM 600).effects = [] := by
  decide +kernel

/-- A retro's wait at no step of its line: cleared, the task stands unstarted and the state meets the contract; held at
place 0, the state meets neither the contract nor `backed`. -/
theorem retro_case :
    ¬ Migrated retro ∧ Migrated retroM ∧ Backed retroM ∧
      taskWaits retroM = [("x", "done", ""), ("r", "running", "")] ∧ ¬ Migrated retroHeld ∧ ¬ Backed retroHeld := by
  decide +kernel

/-! ### A retro at a place its line holds (finding on LW-MIG's (B), `up.sql:124-129` at a56b9307)

The migration clears the wait of every row at no step: a retro, a merge, or past its plan's steps. A merge and a
position past the steps never held a legacy wait (the old `waitForAgent` named no agent there: `record.StepOfPlace`
names a step for `PlaceStep` and `PlaceRetro` alone, `record/plan.go:814-819` on main). A retro did, and where its
line walks the retro after its steps, the loader gives it a place its line holds (`line.go:84-85`, `after(Retro)`).
Cleared, that task runs at its retro waiting for nothing, with no run and no owed start: no agent-available fact, settle
or start work point moves it, and it keeps its agent from every other task. Held instead as (A) holds a step's wait,
at that place with the retro's role, the agent-available fact releases it. -/

def retroStep : LineStep :=
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-7/i", agent := "i" }

/-- Task `c` at its retro, place 2, which its line holds; its wait cleared as (B) clears it. -/
def c : Task :=
  { (default : Task) with id := "c", line := [implStep, retroStep], «at» := 2, state := TaskRunning }
/-- Task `q` at its implementation step, whose agent `i` the retro names too. -/
def q : Task :=
  { (default : Task) with id := "q", line := [implStep], «at» := 1, state := TaskRunning }

def retroCleared : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 3, owner := "LEG-7/architect", tasks := [c], lastEffect := 40 }
/-- The same retro, its wait held as (A) holds a step's, at its core place with the retro's role. -/
def retroHeldAtPlace : State :=
  migrate { retroCleared with tasks := [{ c with wait := WaitAgent }] }
    [migratedWait retroCleared { c with wait := WaitAgent } 41 100] 41

def startPoint : Event :=
  { (default : Event) with
    kind := EventWorkPoint, «at» := 600, point := { kind := "start", subject := "LEG-7/c/2/implementer/agent-wait", episode := 41 } }

/-- The finding: the cleared retro meets the contract and is backed, yet no agent-available fact, settle or start work
point moves it or emits anything, and it keeps its agent from another task's start. -/
theorem retro_cleared_stuck :
    Migrated retroCleared ∧ Backed retroCleared ∧ isStepPlace c 2 = false ∧ (stepAt c 2).2 = true ∧
      step retroCleared avail = (retroCleared, []) ∧ step retroCleared (NewSettle 600) = (retroCleared, []) ∧
      step retroCleared startPoint = (retroCleared, []) ∧ agentBusy retroCleared q implStep "LEG-7/i" = true := by
  decide +kernel

/-- The route: held at its place as (A) holds a step's wait, the retro meets the contract and the agent-available fact
releases it, owing its start. -/
theorem retro_held_released :
    Migrated retroHeldAtPlace ∧ Backed retroHeldAtPlace ∧
      kinds (step retroHeldAtPlace avail) =
        [("close", "LEG-7/c/2/implementer/agent-wait", "started"), ("owe_task", "c", ""),
          ("open", "LEG-7/c/2/implementer/1", "")] := by
  decide +kernel

/-- info: 'Workflow.LegacyWaitsTable.free_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_case
/-- info: 'Workflow.LegacyWaitsTable.busy_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms busy_case
/-- info: 'Workflow.LegacyWaitsTable.two_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_case
/-- info: 'Workflow.LegacyWaitsTable.kept_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_case
/-- info: 'Workflow.LegacyWaitsTable.retro_case' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms retro_case
/-- info: 'Workflow.LegacyWaitsTable.retro_cleared_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_cleared_stuck
/-- info: 'Workflow.LegacyWaitsTable.retro_held_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_held_released

end Workflow.LegacyWaitsTable
