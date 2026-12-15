import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route before the decision of 2026-12-15, which gives the table the workflow
core's Open of a stop's notice and routes a notice's work point to its core (`Workflow.lean` and
`workflow.go` at 32ab1f0d4e1c, before 9a0e1dacc9b2). `workflow_opens_no_notice` refutes it: from the
empty table, the auditor's stop makes a notice entry. `workflow_obligation_created` refutes it too:
its clause that a notice Open makes no entry fails on the same step.
-/

namespace Daemon.Faults.RouteOpenNotice

open Daemon Daemon.WorkflowWitness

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
    let r := Workflow.step (st.s.issues.getD i default) e
    r.2.foldl (coreEffect l issue e.«at») { st with s := { st.s with issues := st.s.issues.set i r.1 } }

def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Core.Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = Workflow.ObligationNotice ∨ ref.kind = "start" then
      let subject := if ref.kind = Workflow.ObligationNotice then
        (ref.subject.dropPrefix ("workflow:" : String)).toString else ref.subject
      let (issue, cut) := Daemon.cut subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else st
  give l st (ownerCheckEvent at_ ref)

def tableEffect (l : Limits) (at_ : Core.Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" ∨ e.kind = "notice_carried" ∨ e.kind = "restart" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

def openNotice (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

theorem open_notice_breaks_workflow_opens_no_notice : ¬ WorkflowNoNotice openNotice := by
  intro h
  have hnone : ∀ x ∈ stopping.table.entries, x.id.kind ≠ Workflow.ObligationNotice := by
    intro x hx
    simp [stopping, Table.empty] at hx
  have hb : (openNotice defaultLimits stopping stopped).1.table.entries.any
      (fun x => x.id.kind == Workflow.ObligationNotice) = true := by decide
  obtain ⟨x, hx, hk⟩ := List.any_eq_true.mp hb
  exact (h defaultLimits stopping stopped).2 hnone x hx (by simpa using hk)

theorem open_notice_breaks_workflow_obligation_created : ¬ WorkflowCreated openNotice := by
  intro h
  have hf : ∃ f ∈ answer stopping stopped, f.kind = Workflow.EffectOpen ∧
      f.open.kind = Workflow.ObligationNotice ∧
      find? (openID f.open) (openNotice defaultLimits stopping stopped).1.table.entries ≠ none := by
    decide
  obtain ⟨f, hf, hk, hn, hsome⟩ := hf
  exact hsome (((h defaultLimits stopping stopped).2.2.2.2.2 f hf hk hn).2
    (by simp [stopping, Table.empty, find?]))

/-- Control: on the auditor's stop the copy leaves the table empty, and `openNotice` makes the
notice's entry. -/
theorem open_notice_control :
    (stepWorkflow defaultLimits stopping stopped).1.table.entries = [] ∧
    (openNotice defaultLimits stopping stopped).1.table.entries.map (·.id.kind) =
      [Workflow.ObligationNotice] := by
  decide

/--
info: 'Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_opens_no_notice' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms open_notice_breaks_workflow_opens_no_notice
/--
info: 'Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms open_notice_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteOpenNotice.open_notice_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_notice_control

end Daemon.Faults.RouteOpenNotice
