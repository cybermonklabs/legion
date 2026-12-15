import Cores.Daemon.WorkflowProofs

/-!
# The start's work point through the composed step, and two faulted routes

`daemon/workflow_start_workpoint_test.go`'s runs: task `b` runs its testing step with the agent
`shared-tester`, and task `a`'s implementer report moves `a` into a testing step of the same agent,
which waits for it and opens the start through the table. In the busy run the start's work point
comes next; in the free run `b`'s tester passes first. At the point the core acts before the owner
check: a busy agent leaves the start open and its architect told, a free one closes it as started,
owes the step from the wait and opens its obligation, and nobody is told.

`ownerFirst` asks the owner check of a start's point before the core, and `dropOwe` answers the
point without the owe: `startCases` holds of `stepWorkflow` and of neither fault. On the free run's
work point, `owner_first_refuted` refutes `workflow_owner_told_at_check` (`ownerFirst` tells the
architect of a start the core closed), and `close_without_owe_refuted` refutes `workflow_forwards`
(`dropOwe` drops the core's owe).
-/

namespace Daemon.Faults.WorkflowStart

open Core Workflow

set_option maxRecDepth 8192
set_option maxHeartbeats 0

def issueKey : String := "LEG-7"
def owner : String := "LEG-1/architect"
def shared : String := "shared-tester"

def tester : LineStep := { (default : LineStep) with
  phase := Testing, role := Tester, claim := "LEG-7/tester", claimAgent := shared }
def implementer : LineStep := { (default : LineStep) with
  phase := Implementing, role := Implementer, claim := "LEG-7/implementer", implements := true }

def issue : State := { (default : State) with
  issue := issueKey, tree := "LEG-1", generation := 3, owner,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
  tasks := [{ (default : Task) with id := "a", line := [implementer, tester], «at» := 1, state := TaskRunning },
            { (default : Task) with id := "b", line := [tester], «at» := 1, state := TaskRunning }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "LEG-7/implementer", entry := 1, given := true },
           { (default : Run) with task := "b", place := 1, role := Tester, claim := "LEG-7/tester", entry := 1, given := true }],
  owed := [{ (default : Owed) with effect := 2, claim := "LEG-7/implementer", task := "a", place := 1, role := Implementer, entry := 1 },
           { (default : Owed) with effect := 1, claim := "LEG-7/tester", task := "b", place := 1, role := Tester, entry := 1 }],
  lastEffect := 2, runningAgentsKnown := true,
  runningAgents := [{ (default : AgentOccupant) with task := "a", claimAgent := "LEG-7/implementer" },
                    { (default : AgentOccupant) with task := "b", claimAgent := shared }] }

/-- The table with the obligation of each task `issue` owes, opened at 900, as `wfOpened` leaves it. -/
def initial : WorkflowState :=
  let t := (stepTable defaultLimits Table.empty
    (openEvent 900 ⟨ObligationStep, "LEG-7/a/1/implementer/1", 2, owner, DeliverBound, 0⟩)).1
  ⟨(stepTable defaultLimits t
    (openEvent 900 ⟨ObligationStep, "LEG-7/b/1/tester/1", 1, owner, DeliverBound, 0⟩)).1, [issue]⟩

def report (key role task claim verdict body : String) : Report := { (default : Report) with
  key, claim, role, task, generation := 3, serving := 3, entry := 1, commit := "h2", verdict, body,
  write := WriteWritten, record := "rec-" ++ key, version := 1, session := "s-" ++ role }

def implemented : WorkflowEvent := workflowCoreEvent issueKey
  (NewReport 5000 (report "implementer-" Implementer "a" "LEG-7/implementer" "" "{\"head\":\"h2\"}"))
def testedB : WorkflowEvent := workflowCoreEvent issueKey
  (NewReport 6000 (report "tester-pass" Tester "b" "LEG-7/tester" VerdictPass "{\"verdict\":\"pass\"}"))

/-- The start `a`'s wait opens: its `await_agent` is the issue's fourth effect. -/
def ref : ID := ⟨"start", "LEG-7/a/2/tester/agent-wait", 4⟩
def point : WorkflowEvent := workflowTableEvent (pointEvent (5000 + defaultLimits.workStart) ref pointWork)

def events (free : Bool) : List WorkflowEvent :=
  if free then [implemented, testedB, point] else [implemented, point]

abbrev Route := Limits → WorkflowState → WorkflowEvent → WorkflowState × List WorkflowEffect

/-- The route's states and answers after each event of `evs`, last first. -/
def run (route : Route) (evs : List WorkflowEvent) : List (WorkflowState × List WorkflowEffect) :=
  evs.foldl (fun acc e => route defaultLimits (acc.headD (initial, [])).1 e :: acc) []

def ownerNotice (f : WorkflowEffect) : Bool :=
  f.part == partTable && f.table.kind == "owner_notice" && f.table.ref == ref && f.table.to == owner

def startOwe (f : WorkflowEffect) : Bool :=
  f.part == partWorkflow && f.workflow.kind == EffectOweTask && f.workflow.owe.task == "a" &&
    f.workflow.owe.place == 2 && f.workflow.owe.fromAgentWait

def awaited (f : WorkflowEffect) : Bool :=
  f.part == partWorkflow && f.workflow.kind == EffectAwaitAgent && f.workflow.id == 4

/-- What both runs do with the start: the report opens it through the core with the start bound, and
at its point a busy agent leaves it open and its owner told, a free one closes it, owes the step from
the wait and opens the step's obligation, telling nobody. -/
def startChecks (route : Route) : Bool :=
  let busy := (run route (events false)).headD (initial, [])
  let free := (run route (events true)).headD (initial, [])
  let opened := (run route [implemented]).headD (initial, [])
  opened.2.any awaited &&
  (find? ref opened.1.table.entries).map (fun x => (x.owner, x.created, x.workPoint)) ==
    some (owner, 5000, 5000 + defaultLimits.workStart) &&
  (find? ref busy.1.table.entries).map (fun x => x.workDue && x.ownerTold) == some true &&
  busy.2.any ownerNotice && !busy.2.any startOwe &&
  (find? ref free.1.table.entries).isNone && !free.2.any ownerNotice && free.2.any startOwe &&
  free.1.table.entries.any fun x => x.id.kind == ObligationStep && x.id.subject == "LEG-7/a/2/tester/2"

abbrev startCases (route : Route) : Prop := startChecks route = true

def ownerFirstWorkPoint (l : Limits) (st : WorkflowRouting) (at_ : Time) (id : ID) : WorkflowRouting :=
  let st := give l st (ownerCheckEvent at_ id)
  if id.kind = ObligationStep ∨ id.kind = ObligationNotice ∨ id.kind = "start" then
    let subject := if id.kind = ObligationNotice then
      (id.subject.dropPrefix ("workflow:" : String)).toString else id.subject
    let (issue, found) := cut subject
    if found then core l st issue (NewWorkPoint at_ id.kind id.subject id.episode) else st
  else st

def ownerFirstEffect (l : Limits) (at_ : Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then ownerFirstWorkPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def ownerFirst (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partTable ∧ (e.table.kind = "point" ∨ e.table.kind = "notice_carried" ∨ e.table.kind = "restart") then
    let r := stepTable l s.table e.table
    let st := r.2.foldl (ownerFirstEffect l e.table.at_) { s := { s with table := r.1 }, effects := [] }
    (st.s, st.effects)
  else stepWorkflow l s e

def dropOwe (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  if e.part = partTable then (r.1, r.2.filter fun f => !startOwe f) else r

theorem start_cases : startCases stepWorkflow := by decide +kernel

theorem free_core_closes_started_then_owes_and_opens :
    ((Workflow.step (((run stepWorkflow [implemented, testedB]).headD (initial, [])).1.issues.headD default)
        (NewWorkPoint (5000 + defaultLimits.workStart) ref.kind ref.subject ref.episode)).2.map
      (fun f => (f.kind, f.close.outcome, f.owe.fromAgentWait, f.«open».kind))) =
      [(EffectClose, Started, false, ""), (EffectOweTask, default, true, ""),
       (EffectOpen, default, false, ObligationStep)] := by decide +kernel

/-- The free run's state when the start's work point comes: `b`'s tester passed, so the agent is
free. -/
def freeSt : WorkflowState :=
  (stepWorkflow defaultLimits (stepWorkflow defaultLimits initial implemented).1 testedB).1

theorem free_inv : Inv freeSt.table :=
  workflow_keeps_inv _ _ _ (workflow_keeps_inv _ _ _ (inv_step _ _ _ (inv_step _ _ _ inv_empty)))

/-- The free run reaches the branch of R7's work point where the core's step ends the obligation:
the start is open, due and its owner not told; the core closes it as started; and the step tells
no one. -/
theorem free_point_ends_start_tells_no_one :
    (find? ref freeSt.table.entries).map
        (fun x => (decide (x.workPoint ≤ point.table.at_), x.workDue, x.ownerTold)) =
      some (true, false, false) ∧
    EndedByCore freeSt point ref ∧
    (stepWorkflow defaultLimits freeSt point).2.any ownerNotice = false := by
  decide +kernel

theorem owner_first_refuted : ¬ WorkflowOwnerTold ownerFirst := by
  intro h
  have hf : ∃ f ∈ (ownerFirst defaultLimits freeSt point).2, f.part = partTable ∧
      f.table.kind = "owner_notice" ∧ f.table.ref = ref := by decide +kernel
  obtain ⟨f, hf, hp, hk, hr⟩ := hf
  obtain ⟨-, -, -, -, hnot, -⟩ := (h defaultLimits freeSt point free_inv).2 f hf hp hk
  exact hnot (by rw [hr]; exact free_point_ends_start_tells_no_one.2.1)

/-- Control: on the free run's work point the copy tells no one and `ownerFirst` tells the
architect. -/
theorem owner_first_control :
    (stepWorkflow defaultLimits freeSt point).2.any ownerNotice = false ∧
    (ownerFirst defaultLimits freeSt point).2.any ownerNotice = true := by
  decide +kernel

theorem close_without_owe_refuted : ¬ WorkflowForwards dropOwe := by
  intro h
  have hne : (dropOwe defaultLimits freeSt point).2.filter (·.part == partWorkflow) ≠
      ((answer freeSt point).filter (fun g => !isC5 g)).map (forwarded (answeredIssue point)) := by
    decide +kernel
  exact hne (h defaultLimits freeSt point)

/-- Control: on the free run's work point the copy passes on the core's owe and `dropOwe` does
not. -/
theorem close_without_owe_control :
    (stepWorkflow defaultLimits freeSt point).2.any startOwe = true ∧
    (dropOwe defaultLimits freeSt point).2.any startOwe = false := by
  decide +kernel

/-- info: 'Daemon.Faults.WorkflowStart.start_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_cases
/--
info: 'Daemon.Faults.WorkflowStart.free_core_closes_started_then_owes_and_opens' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms free_core_closes_started_then_owes_and_opens
/-- info: 'Daemon.Faults.WorkflowStart.owner_first_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner_first_refuted
/-- info: 'Daemon.Faults.WorkflowStart.close_without_owe_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_without_owe_refuted
/--
info: 'Daemon.Faults.WorkflowStart.free_point_ends_start_tells_no_one' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms free_point_ends_start_tells_no_one
/-- info: 'Daemon.Faults.WorkflowStart.owner_first_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner_first_control
/--
info: 'Daemon.Faults.WorkflowStart.close_without_owe_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms close_without_owe_control
/-- info: 'Daemon.Faults.WorkflowStart.free_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_inv

end Daemon.Faults.WorkflowStart
