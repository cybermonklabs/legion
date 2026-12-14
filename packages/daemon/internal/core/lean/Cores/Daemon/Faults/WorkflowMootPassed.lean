import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route has no case for the workflow core's Moot, so a Moot passes through as an
effect of the step and the table never hears of it. The tester's fail then withdraws the
implementer's task it supersedes in the core, and the table keeps its obligation open.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def coreEffectMootPassed (l : Limits) (issue : String) (at_ : Core.Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

def stepMootPassed (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let r := Workflow.step (st.s.issues.getD i default) e.workflow
      let st := r.2.foldl (coreEffectMootPassed l e.issue e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      (st.s, st.effects)
  else stepWorkflow l s e

theorem moot_passed_breaks_workflow_obligation_kept : ¬ WorkflowKept stepMootPassed := by
  intro h
  have hx : find? owedID superseding.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hends : CoreEnds superseding failed owedID := by
    have hany : (coreAnswer superseding failed).any
        (fun f => f.kind == Workflow.EffectMoot && mootID f.moot == owedID) = true := by decide
    obtain ⟨f, hf, hm⟩ := List.any_eq_true.mp hany
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact ⟨f, hf, Or.inr hm⟩
  have hgone := ((h defaultLimits superseding failed owedTable_inv owedID x hx).1 hends).1
  have hkept : find? owedID (stepMootPassed defaultLimits superseding failed).1.table.entries ≠ none := by
    decide
  exact hkept hgone

/--
info: 'Daemon.Faults.moot_passed_breaks_workflow_obligation_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moot_passed_breaks_workflow_obligation_kept

end Daemon.Faults
