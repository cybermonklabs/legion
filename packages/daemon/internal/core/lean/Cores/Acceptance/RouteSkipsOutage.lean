import Cores.Daemon.WorkflowProofs

/-!
# Acceptance defect: the routed step has no `deadline_met` or `outage_item_holds`

The table's `deadline_met` and `outage_item_holds` are proved over `stepTable`; the composed step
with the workflow core in it (`stepWorkflow`) carries only `WorkflowCreated`, `WorkflowKept` and
`WorkflowOwnerTold`. `skipOutage` is `stepWorkflow` except that it ignores every outage point event.
It satisfies all three routed statements, while an obligation open at its outage point never joins
an outage item, so nothing reaches a person by its deadline.

Once the composed step carries its own `deadline_met` (and `outage_item_holds`), `skipOutage` is a
planted fault that one of them refutes.
-/

namespace Acceptance.RouteSkipsOutage

open Daemon Core

def isOutagePoint (e : WorkflowEvent) : Prop :=
  e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage

instance (e : WorkflowEvent) : Decidable (isOutagePoint e) := by unfold isOutagePoint; infer_instance

def skipOutage (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isOutagePoint e then (s, []) else stepWorkflow l s e

theorem coreAnswer_table (s : WorkflowState) (e : WorkflowEvent) (h : e.part = partTable) : coreAnswer s e = [] := by
  unfold coreAnswer
  have : e.part ≠ partWorkflow := by rw [h]; decide
  simp [this]

theorem skipOutage_satisfies_created : WorkflowCreated skipOutage := by
  intro l s e
  unfold skipOutage
  split
  · rename_i h
    refine ⟨by simp, ?_, ?_⟩
    · intro f hf
      rw [coreAnswer_table s e h.1] at hf
      simp at hf
    · intro _ id x hx hn
      rw [hx] at hn
      simp at hn
  · exact workflow_obligation_created l s e

theorem skipOutage_satisfies_kept : WorkflowKept skipOutage := by
  intro l s e hinv id x hx
  unfold skipOutage
  split
  · rename_i h
    refine ⟨?_, Or.inl ⟨x, hx, rfl⟩⟩
    rintro ⟨f, hf, -⟩
    rw [coreAnswer_table s e h.1] at hf
    simp at hf
  · exact workflow_obligation_kept l s e hinv id x hx

theorem skipOutage_satisfies_owner_told : WorkflowOwnerTold skipOutage := by
  intro l s e
  unfold skipOutage
  split
  · rename_i h
    refine ⟨?_, by simp⟩
    intro x _ _ hp
    rw [h.2.2] at hp
    exact absurd hp (by decide)
  · exact workflow_owner_told_at_check l s e

open Daemon.WorkflowWitness in
/-- The implementer's obligation of `delivering` (opened at 100, outage point 3880100): at its
outage point event the routed step puts it in an outage item; `skipOutage` answers nothing and
leaves it in none. -/
theorem skipOutage_loses_the_outage_item :
    let e := workflowTableEvent (pointEvent 3880100 owedID pointOutage)
    (find? owedID delivering.table.entries).map (·.outagePoint) = some 3880100 ∧
    (stepWorkflow defaultLimits delivering e).2.any (fun f => f.table.kind == "outage_join") = true ∧
    (skipOutage defaultLimits delivering e).2 = [] ∧
    (find? owedID (skipOutage defaultLimits delivering e).1.table.entries).map (·.outage) = some 0 := by
  decide

#print axioms skipOutage_satisfies_created
#print axioms skipOutage_satisfies_kept
#print axioms skipOutage_satisfies_owner_told
#print axioms skipOutage_loses_the_outage_item

end Acceptance.RouteSkipsOutage
