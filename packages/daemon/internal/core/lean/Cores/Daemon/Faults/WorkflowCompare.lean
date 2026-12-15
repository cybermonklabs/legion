import Cores.Daemon.Workflow

/-!
# Planted comparison fault: the route gives the table no owner check after a work point

A copy of `stepWorkflow` whose `workPoint` gives the workflow core its work point and stops there.
The Go comparison runs it against Go's `StepWorkflow` and must name the first event that differs and
the field: the first work point whose entry its core leaves in the table, where Go tells the owner.
It repeats only the definitions its change passes through.
-/

namespace Daemon.Faults.WorkflowCompare

def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Core.Time) (ref : ID) : WorkflowRouting :=
  if ref.kind = Workflow.ObligationStep ∨ ref.kind = Workflow.ObligationNotice then
    let subject := if ref.kind = Workflow.ObligationNotice then
      (ref.subject.dropPrefix ("workflow:" : String)).toString else ref.subject
    let (issue, cut) := Daemon.cut subject
    if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
  else st

def tableEffect (l : Limits) (at_ : Core.Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" ∨ e.kind = "notice_carried" ∨ e.kind = "restart" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

def stepNoOwnerCheck (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

end Daemon.Faults.WorkflowCompare
