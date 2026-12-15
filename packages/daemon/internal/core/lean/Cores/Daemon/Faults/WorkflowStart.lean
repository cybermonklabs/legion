import Cores.Daemon.Workflow

namespace Daemon.Faults.WorkflowStart

open Core Workflow

set_option maxRecDepth 8192
set_option maxHeartbeats 0

def ref : ID := ⟨"start", "LEG-7/a/1/reviewer/agent-wait", 1⟩
def claim : String := "LEG-7/reviewer"
def owner : String := "LEG-1/architect"
def start : Owe := { (default : Owe) with claim, role := Reviewer, task := "a", place := 1, phase := Reviewing }
def waiter : AgentWaiter := { (default : AgentWaiter) with generation := 3, task := "a", place := 1,
  role := Reviewer, claim, claimAgent := claim, since := 100, episode := 1, start }
def issue (busy : Bool) : State := { (default : State) with
  issue := "LEG-7", generation := 3, owner, lastEffect := 2,
  tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, wait := WaitAgent,
    line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, claim }] }],
  agentWaiters := [waiter], runningAgentsKnown := true,
  runningAgents := if busy then [{ (default : AgentOccupant) with task := "b", claimAgent := claim }] else [] }
def initial (busy : Bool) : WorkflowState :=
  ⟨(stepTable defaultLimits Table.empty
    (openEvent 100 ⟨ref.kind, ref.subject, ref.episode, owner, StartBound, 0⟩)).1, [issue busy]⟩
def point : WorkflowEvent := workflowTableEvent (pointEvent 900100 ref pointWork)

abbrev Route := Limits → WorkflowState → WorkflowEvent → WorkflowState × List WorkflowEffect

def ownerNotice (f : WorkflowEffect) : Bool :=
  f.part == partTable && f.table.kind == "owner_notice" && f.table.ref == ref && f.table.to == owner

def taskOwe (f : WorkflowEffect) : Bool :=
  f.part == partWorkflow && f.workflow.kind == EffectOweTask && f.workflow.owe.task == "a" &&
    f.workflow.owe.fromAgentWait

def startCases (route : Route) : Prop :=
  let busy := route defaultLimits (initial true) point
  let free := route defaultLimits (initial false) point
  (find? ref busy.1.table.entries).map (fun x => x.workDue && x.ownerTold) = some true ∧
  busy.2.any ownerNotice = true ∧ busy.2.any taskOwe = false ∧
  find? ref free.1.table.entries = none ∧ free.2.any ownerNotice = false ∧
  free.2.any taskOwe = true ∧
  (free.1.table.entries.any fun x => x.id.kind == ObligationStep &&
    x.id.subject == "LEG-7/a/1/reviewer/1") = true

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
  (r.1, r.2.filter fun f => !taskOwe f)

theorem start_cases : startCases stepWorkflow := by decide

theorem free_core_closes_started_then_owes_and_opens :
    ((Workflow.step (issue false) (NewWorkPoint 900100 ref.kind ref.subject ref.episode)).2.map
      (fun f => (f.kind, f.close.outcome, f.owe.fromAgentWait, f.«open».kind))) =
      [(EffectClose, Started, false, ""), (EffectOweTask, default, true, ""),
       (EffectOpen, default, false, ObligationStep)] := by decide

theorem owner_first_refuted : ¬ startCases ownerFirst := by decide

theorem close_without_owe_refuted : ¬ startCases dropOwe := by decide

end Daemon.Faults.WorkflowStart
