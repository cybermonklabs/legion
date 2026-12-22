import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route opens every step obligation of the workflow core under the start bound, as
if each owed task went to a worker with no running session, in place of the deliver bound the core
names. The planner's pass then makes the implementer's obligation with its work point 15 minutes
after the report, not 2.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def coreEffectStartBound (l : Limits) (issue owner : String) (at_ : Core.Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : WorkflowRouting :=
  if f.kind = Workflow.EffectOpen ∧ f.open.kind = Workflow.ObligationStep then
    give l st (openEvent at_ { f.open with workLimit := Core.StartBound })
  else coreEffect l issue owner at_ st f

def stepStartBound (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let si := st.s.issues.getD i default
      let r := Workflow.step si e.workflow
      let st := r.2.foldl (coreEffectStartBound l e.issue si.owner e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      let st := if e.workflow.kind = Workflow.EventReport then
        si.tasks.foldl (answerRound l e.issue e.workflow.«at» r.1) st else st
      (st.s, st.effects)
  else stepWorkflow l s e

theorem start_bound_breaks_workflow_obligation_created : ¬ WorkflowCreated stepStartBound := by
  intro h
  obtain ⟨-, -, hmade, -, -⟩ := h defaultLimits opening passed
  have hw : (stepStartBound defaultLimits opening passed).1.table.entries.map (fun x => (x.id.kind, x.workPoint)) =
      [("step", 900200)] := by decide +kernel
  cases hent : (stepStartBound defaultLimits opening passed).1.table.entries with
  | nil => rw [hent] at hw; simp at hw
  | cons x rest =>
    rw [hent] at hw
    simp only [List.map_cons, List.cons.injEq, Prod.mk.injEq] at hw
    obtain ⟨⟨hkind, hwp⟩, -⟩ := hw
    have hfind : find? x.id (stepStartBound defaultLimits opening passed).1.table.entries = some x := by
      rw [hent]; simp [find?]
    obtain ⟨⟨-, -, -, hk, -⟩, -⟩ := hmade inv_empty x.id x hfind (by simp [opening, Table.empty, find?])
    rcases hk with ⟨-, hwp'⟩ | ⟨hkind', -⟩ | ⟨hkind', -⟩
    · rw [hwp] at hwp'; exact absurd hwp' (by decide)
    · rw [hkind] at hkind'; exact absurd hkind' (by decide)
    · rw [hkind] at hkind'; exact absurd hkind' (by decide)

/--
info: 'Daemon.Faults.start_bound_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms start_bound_breaks_workflow_obligation_created

end Daemon.Faults
