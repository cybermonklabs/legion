import Cores.Daemon.WorkflowAsked

/-!
Planted fault: the route as it was before LEGION 2026-12-17 22:45Z, which passes on a read of a task's
own head (`read_attestations`), a join or a round the workflow core asks and gives the table no Open
for it, so nothing times that wait (coverage row 9: a production read that was never answered).
`workflow_read_join_deadline_met` refutes it: from the empty table the tester's held pass asks the
read of task `a`'s head, the only Open of its kind and subject in the answer, and after the step the
table holds no obligation of it, nor does the answer end one. The control: the copy holds the read's
obligation after the same step.
-/

namespace Daemon.Faults.RouteNoReadObligation

open Daemon Daemon.WorkflowWitness

/-- `coreEffect` with no Open for an asked read, join or round. -/
def coreEffect (l : Limits) (issue : String) (at_ : Core.Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then give l st (mootEvent at_ f.moot)
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let b := st.s.issues.getD i default
    let r := Workflow.step b e
    (askedEnds b r.1 e r.2 issue st.s.table.entries ++ r.2).foldl (coreEffect l issue e.«at»)
      { st with s := { st.s with issues := st.s.issues.set i r.1 } }

def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Core.Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := Daemon.cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else if ref.kind = ObligationRead ∨ ref.kind = ObligationJoin then
      let (issue, cut) := Daemon.cut ref.subject
      if cut then asked l st issue at_ ref else st
    else st
  give l st (ownerCheckEvent at_ ref)

def tableEffect (l : Limits) (at_ : Core.Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

def noReadObligation (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

/-- The tester's held pass from the empty table. -/
def passRun : List WorkflowEvent := [gatedPass]

/-- The read the pass asks, and the Open the copy gives the table for it. -/
def readAsk : Workflow.Effect := (answer gating gatedPass).getD 0 default
def readOpen : Core.Open := ⟨ObligationRead, "L-7/a/2/read/0/1", 1, "L-1/architect", Core.DeliverBound, 0⟩

theorem no_read_obligation_breaks_workflow_read_join_deadline_met :
    ¬ WorkflowReadJoinDeadlineMet noReadObligation := by
  intro h
  have hg : readAsk ∈ answer (wfStateAt noReadObligation defaultLimits gating passRun 0) gatedPass := by
    decide +kernel
  have ho : askedOpen (answeredIssue gatedPass)
      (answerOwner (wfStateAt noReadObligation defaultLimits gating passRun 0) gatedPass) readAsk =
      some readOpen := by
    decide +kernel
  have habove : above (wfStateAt noReadObligation defaultLimits gating passRun 0).table.highest
      (openID readOpen) = true := by decide +kernel
  have hheld : holds (wfStateAt noReadObligation defaultLimits gating passRun 0).table readOpen.kind
      readOpen.subject = false := by decide +kernel
  have hone : (answer (wfStateAt noReadObligation defaultLimits gating passRun 0) gatedPass).countP
      (opensOf (answeredIssue gatedPass) readOpen.kind readOpen.subject) = 1 := by decide +kernel
  rcases h defaultLimits gating passRun 0 gatedPass readAsk readOpen rfl rfl hg ho habove hheld hone with
    hend | ⟨x, hx, -⟩
  · revert hend
    unfold EndedByCore
    decide +kernel
  · have hnone : find? (openID readOpen)
        (wfStateAt noReadObligation defaultLimits gating passRun 1).table.entries = none := by decide +kernel
    rw [hnone] at hx
    cases hx

/-- Control: after the same pass the copy holds the read's obligation, and `noReadObligation` holds
none. -/
theorem no_read_obligation_control :
    (find? (openID readOpen) (wfStateAt stepWorkflow defaultLimits gating passRun 1).table.entries).isSome = true ∧
    (wfStateAt noReadObligation defaultLimits gating passRun 1).table.entries = [] := by
  decide +kernel

/--
info: 'Daemon.Faults.RouteNoReadObligation.no_read_obligation_breaks_workflow_read_join_deadline_met' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_read_obligation_breaks_workflow_read_join_deadline_met
/--
info: 'Daemon.Faults.RouteNoReadObligation.no_read_obligation_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_read_obligation_control

end Daemon.Faults.RouteNoReadObligation
