import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.WorkflowRun
import Cores.Workflow.PullRequestMergeWitness

/-!
# R9's witnesses through the routed step

R9: "Witnesses: for each input of the list, a reachable sequence with it. One reachable sequence
keeps the assumption, creates and closes an obligation of each kind". Each run here goes through
`stepWorkflow` and states what the step answers and what the table does:

- `one_run_each_kind`: from the empty table, a `start` obligation made and closed `started`, and a
  `step` obligation made and closed `delivered`, its only point event at the time asked.
- one witness for each event of the workflow core the composed step takes besides a report, a
  delivery and a work point: `await_agent_routed`, `agent_available_routed`,
  `agent_waits_withdrawn_routed`, `settle_routed`, `settle_run_end_routed`,
  `settle_start_routed` and `merge_routed` (a pull request's merge).
- `workflow_outage_new_item_coverage`: an outage item ends, and the next outage point opens a new
  one.

R9's run with "an owner whose session starts briefly and stops before a turn" needs sessions, which
no core of this slice holds: it is a gap of this entry.

`one_run_each_kind`, `await_agent_routed`, `agent_available_routed`, `agent_waits_withdrawn_routed`
and `settle_routed` start from the empty table; `settle_run_end_routed`, `settle_start_routed` and
`merge_routed` from a table the table's own step made (`WorkflowWitness.owedTable`, `mergeTable`).
Each issue state is built for its event, as the workflow core's own witnesses are (`C5.lean`
`C5Witness`, `PullRequestMergeWitness.lean`); the settle's is `SettlePasses.settleState`'s, written
here so this module does not build the settle proofs.
-/

namespace Daemon.WorkflowWitness

open Core Workflow

/-- Each effect of a step as its part and kind. -/
def routedKinds (fs : List WorkflowEffect) : List (String × String) :=
  fs.map fun f => (f.part, if f.part = partTable then f.table.kind else f.workflow.kind)

/-! ## One run that creates and closes a `start` and a `step` -/

/-- The start fault's issue, owing nothing. -/
def issue0 : State := { Faults.WorkflowStart.issue with owed := [] }

def start0 : WorkflowState := ⟨Table.empty, [issue0]⟩

/-- The start `a`'s implementer report holds for the busy `shared-tester`. -/
def startRef : ID := ⟨"start", "LEG-7/a/2/tester/agent-wait", 3⟩
/-- The tester's step the start's work point owes. -/
def stepRef : ID := ⟨ObligationStep, "LEG-7/a/2/tester/2", 10⟩

def heldStartPoint : WorkflowEvent :=
  workflowTableEvent (pointEvent (5000 + defaultLimits.workStart) startRef pointWork)

def deliveredStep : WorkflowEvent := workflowCoreEvent Faults.WorkflowStart.issueKey (NewDelivered 905100 10)

def oneRun : List WorkflowEvent :=
  [Faults.WorkflowStart.implemented, Faults.WorkflowStart.testedB, heldStartPoint, deliveredStep]

def held (evs : List WorkflowEvent) (k : Nat) : List ID :=
  (wfStateAt stepWorkflow defaultLimits start0 evs k).table.entries.map (·.id)

/-- From the empty table and an issue owing nothing: `a`'s implementer report holds `a`'s testing
start for the busy `shared-tester` and opens a `start` obligation; `b`'s tester passes; at the
start's work point the core closes the start `started`, owes the step and opens its `step`
obligation; the delivery of that owe closes it `delivered`. The only point event comes at the time
the step asked, so the run keeps the runner allowance. -/
theorem one_run_each_kind :
    start0.table = Table.empty ∧ issue0.owed = [] ∧
    held oneRun 1 = [startRef] ∧ held oneRun 2 = [startRef] ∧ held oneRun 3 = [stepRef] ∧
    held oneRun 4 = [] ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 oneRun 2) heldStartPoint).any
      (fun f => f.kind == EffectClose && closeID f.close == startRef && f.close.outcome == Core.Started) ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 oneRun 3) deliveredStep).any
      (fun f => f.kind == EffectClose && closeID f.close == stepRef && f.close.outcome == Core.Delivered) ∧
    ((wfEffectsAt stepWorkflow defaultLimits start0 oneRun 0).filter (fun f =>
      f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointWork)).map
        (·.table.at_) = [5000 + defaultLimits.workStart] := by
  decide +kernel

/-! ## The core's other events through the routed step -/

/-- Task `a` at place 2, handed its implementer start while its agent is busy. -/
def awaitHeld : WorkflowState := ⟨Table.empty, [C5Witness.at_ 2]⟩
def awaitAgent : WorkflowEvent := workflowCoreEvent "L-7" (NewAwaitAgent 300 C5Witness.implStart)

/-- An `await_agent` holds the start: the core answers it and the start's Open, the step passes on
the `await_agent`, and the table makes the `start` obligation with the start limit and asks for its
three points. -/
theorem await_agent_routed :
    (answer awaitHeld awaitAgent).map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    routedKinds (stepWorkflow defaultLimits awaitHeld awaitAgent).2 =
      [(partWorkflow, EffectAwaitAgent), (partTable, "ask_point"), (partTable, "ask_point"),
       (partTable, "ask_point")] ∧
    (stepWorkflow defaultLimits awaitHeld awaitAgent).1.table.entries.map
        (fun x => (x.id, x.created, x.workPoint)) =
      [(⟨"start", "L-7/a/2/implementer/agent-wait", 1⟩, 300, 300 + defaultLimits.workStart)] := by
  decide +kernel

def availableB : WorkflowEvent := workflowCoreEvent Faults.WorkflowStart.issueKey (NewAgentAvailable 6100 3)

def availableRun : List WorkflowEvent :=
  [Faults.WorkflowStart.implemented, Faults.WorkflowStart.testedB, availableB]

/-- From the empty table: once `b`'s tester passed, the agent-available fact of the generation
finds `shared-tester` free; the core closes `a`'s held start `started`, owes the step and opens it;
the table drops the `start` obligation and makes the `step` one. -/
theorem agent_available_routed :
    held availableRun 2 = [startRef] ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 availableRun 2) availableB).any
      (fun f => f.kind == EffectClose && closeID f.close == startRef && f.close.outcome == Core.Started) ∧
    routedKinds (wfEffectsAt stepWorkflow defaultLimits start0 availableRun 2) =
      [(partWorkflow, EffectOweTask), (partTable, "ask_point"), (partTable, "ask_point"),
       (partTable, "ask_point")] ∧
    held availableRun 3 = [stepRef] := by
  decide +kernel

def withdrawnA : WorkflowEvent :=
  workflowCoreEvent Faults.WorkflowStart.issueKey (NewAgentWaitsWithdrawn 5100 3 Core.Backlog)

def withdrawnRun : List WorkflowEvent := [Faults.WorkflowStart.implemented, withdrawnA]

/-- From the empty table: a withdrawal of the generation's held starts by a backlog move moots
`a`'s start; the table drops the `start` obligation and answers nothing. -/
theorem agent_waits_withdrawn_routed :
    held withdrawnRun 1 = [startRef] ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 withdrawnRun 1) withdrawnA).any
      (fun f => f.kind == EffectMoot && mootID f.moot == startRef && f.moot.by_ == Core.Backlog) ∧
    wfEffectsAt stepWorkflow defaultLimits start0 withdrawnRun 1 = [] ∧
    held withdrawnRun 2 = [] := by
  decide +kernel

/-- `SettlePasses.settleState`: task `a` is held for its children at its retro, place 2, with no
hold left on the acceptance, and an open run of its own retro's place that is not the retro of no
phase; task `c` runs at its testing place waiting for a join a re-admission carried. -/
def settleState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4,
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskHeldForChildren,
      line := [
        { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
        { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }] },
    { (default : Task) with
      id := "c", «at» := 1, state := TaskRunning, wait := WaitJoin, joinUnqueued := true, joinAttempt := 2,
      line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t" }] }],
  openRuns := [
    { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1, retroOpen := false }] }

def settling : WorkflowState := ⟨Table.empty, [settleState]⟩
def settle : WorkflowEvent := workflowCoreEvent "L-7" (NewSettle 300)

/-- A settle that passes a step on: the core ends the step, owes the next one, opens it and joins;
the step passes on the end, the owe and the join, and the table makes the `step` obligation. -/
theorem settle_routed :
    routedKinds (stepWorkflow defaultLimits settling settle).2 =
      [(partWorkflow, EffectEndStep), (partWorkflow, EffectOweTask), (partTable, "ask_point"),
       (partTable, "ask_point"), (partTable, "ask_point"), (partWorkflow, EffectJoin)] ∧
    (stepWorkflow defaultLimits settling settle).1.table.entries.map (·.id) =
      [⟨ObligationStep, "L-7/a/2/implementer/1", 6⟩] := by
  decide +kernel

/-- Task `a` owed its implementer step, whose run of generation 2 generation 3 finds over, with the
step's obligation in the table. -/
def overRunning : WorkflowState := ⟨owedTable, [C5Witness.overRun]⟩

/-- A settle that finds the owed step's run over: the core moots the owe by the run's end and ends
the step; the table drops the `step` obligation. -/
theorem settle_run_end_routed :
    overRunning.table.entries.map (·.id) = [owedID] ∧
    (answer overRunning settle).any
      (fun f => f.kind == EffectMoot && mootID f.moot == owedID && f.moot.by_ == Core.RunEnd) ∧
    routedKinds (stepWorkflow defaultLimits overRunning settle).2 = [(partWorkflow, EffectEndStep)] ∧
    (stepWorkflow defaultLimits overRunning settle).1.table.entries = [] := by
  decide +kernel

def settleStart : WorkflowEvent := workflowCoreEvent "L-7" C5Witness.startingElsewhere

/-- The settle before task `b`'s start at place 9 finds the owed step's run over, as `settle` does. -/
theorem settle_start_routed :
    (answer overRunning settleStart).any
      (fun f => f.kind == EffectMoot && mootID f.moot == owedID && f.moot.by_ == Core.RunEnd) ∧
    routedKinds (stepWorkflow defaultLimits overRunning settleStart).2 =
      [(partWorkflow, EffectEndStep)] ∧
    (stepWorkflow defaultLimits overRunning settleStart).1.table.entries = [] := by
  decide +kernel

/-- The merger's step obligation `PullRequestMergeWitness.before` owes. -/
def mergerID : ID := ⟨ObligationStep, "LEG-7/a/2/merger/1", 1⟩

def mergeTable : Table :=
  (stepTable defaultLimits Table.empty
    (openEvent 50 ⟨mergerID.kind, mergerID.subject, mergerID.episode, "", DeliverBound, 0⟩)).1

def merging : WorkflowState := ⟨mergeTable, [PullRequestMergeWitness.before]⟩
def merge : WorkflowEvent := workflowCoreEvent "LEG-7" PullRequestMergeWitness.merged

/-- The issue's own pull request merges at the held completion's head: the core moves the task to
its merging step, supersedes the owed merger's task and takes the merge; the step passes the
take-merge on and the table drops the superseded `step` obligation. -/
theorem merge_routed :
    merging.table.entries.map (·.id) = [mergerID] ∧
    (answer merging merge).any
      (fun f => f.kind == EffectMoot && mootID f.moot == mergerID && f.moot.by_ == Core.EntrySuperseded) ∧
    (routedKinds (stepWorkflow defaultLimits merging merge).2).contains (partWorkflow, EffectTakeMerge) ∧
    (stepWorkflow defaultLimits merging merge).1.table.entries = [] := by
  decide +kernel

/-! ## An outage item ends, and the next outage point opens a new one -/

def taskA : ID := ⟨ObligationStep, "LEG-7/a/1/implementer/1", 2⟩
def taskB : ID := ⟨ObligationStep, "LEG-7/b/1/tester/1", 1⟩

/-- `a`'s obligation, opened at 900, reaches its outage point 3880900. -/
def outageA : WorkflowEvent := workflowTableEvent (pointEvent 3880900 taskA pointOutage)

/-- `a`'s implementer reports after it: its obligation closes `advanced`. -/
def reportA : WorkflowEvent := workflowCoreEvent Faults.WorkflowStart.issueKey
  (NewReport 3881000
    (Faults.WorkflowStart.report "implementer-" Implementer "a" "LEG-7/implementer" "" "{\"head\":\"h2\"}"))

/-- `b`'s obligation reaches its outage point. -/
def outageB : WorkflowEvent := workflowTableEvent (pointEvent 3881100 taskB pointOutage)

def afterA : WorkflowState := (stepWorkflow defaultLimits Faults.WorkflowStart.initial outageA).1

/-- Item 1 ended: no item open, and item 1 the last opened. -/
def ended : WorkflowState := (stepWorkflow defaultLimits afterA reportA).1

/-- The outage items a step's joins and ends name. -/
def joinItems (fs : List WorkflowEffect) : List (String × ID × Int64) :=
  (fs.filter fun f => f.part == partTable &&
      (f.table.kind == "outage_join" || f.table.kind == "outage_end")).map
    fun f => (f.table.kind, f.table.ref, f.table.item)

/-- `a` joins item 1 at its outage point; `a`'s report ends item 1; at `b`'s outage point, no item
open, `b` opens item 2, which is then the last opened. -/
theorem workflow_outage_new_item_coverage :
    joinItems (stepWorkflow defaultLimits Faults.WorkflowStart.initial outageA).2 = [("outage_join", taskA, 1)] ∧
    joinItems (stepWorkflow defaultLimits afterA reportA).2 = [("outage_end", default, 1)] ∧
    (ended.table.outage, ended.table.lastOutage) = (0, 1) ∧
    joinItems (stepWorkflow defaultLimits ended outageB).2 = [("outage_join", taskB, 2)] ∧
    (stepWorkflow defaultLimits ended outageB).1.table.lastOutage = 2 := by
  decide +kernel

end Daemon.WorkflowWitness

/-- info: 'Daemon.WorkflowWitness.one_run_each_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.one_run_each_kind
/-- info: 'Daemon.WorkflowWitness.await_agent_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.await_agent_routed
/-- info: 'Daemon.WorkflowWitness.agent_available_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.agent_available_routed
/-- info: 'Daemon.WorkflowWitness.agent_waits_withdrawn_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.agent_waits_withdrawn_routed
/-- info: 'Daemon.WorkflowWitness.settle_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.settle_routed
/-- info: 'Daemon.WorkflowWitness.settle_run_end_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.settle_run_end_routed
/-- info: 'Daemon.WorkflowWitness.settle_start_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.settle_start_routed
/-- info: 'Daemon.WorkflowWitness.merge_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.merge_routed
/-- info: 'Daemon.WorkflowWitness.workflow_outage_new_item_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.workflow_outage_new_item_coverage
