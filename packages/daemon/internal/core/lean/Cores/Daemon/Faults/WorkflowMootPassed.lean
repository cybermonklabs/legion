import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route has no case for the workflow core's Moot, so a Moot passes through as an
effect of the step and the table never hears of it. The tester's fail then withdraws the
implementer's task it supersedes in the core, and the table keeps its obligation open.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def coreEffectMootPassed (l : Limits) (issue owner : String) (at_ : Core.Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectRound then give l st (openEvent at_ (roundOpen issue owner f))
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

def stepMootPassed (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let si := st.s.issues.getD i default
      let r := Workflow.step si e.workflow
      let st := r.2.foldl (coreEffectMootPassed l e.issue si.owner e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      let st := if e.workflow.kind = Workflow.EventReport then
        si.tasks.foldl (answerRound l e.issue e.workflow.«at» r.1) st else st
      (st.s, st.effects)
  else stepWorkflow l s e

theorem moot_passed_breaks_workflow_obligation_kept : ¬ WorkflowKept stepMootPassed := by
  intro h
  have hx : find? owedID superseding.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hends : EndedByCore superseding failed owedID := by decide +kernel
  have hgone := ((h defaultLimits superseding failed owedTable_inv owedID x hx).1 hends).1
  have hkept : find? owedID (stepMootPassed defaultLimits superseding failed).1.table.entries ≠ none := by
    decide +kernel
  exact hkept hgone

/--
info: 'Daemon.Faults.moot_passed_breaks_workflow_obligation_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moot_passed_breaks_workflow_obligation_kept

end Daemon.Faults
