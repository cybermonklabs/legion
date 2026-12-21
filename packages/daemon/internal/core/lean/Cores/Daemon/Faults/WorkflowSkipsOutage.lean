import Cores.Daemon.WorkflowProofs

/-!
Planted fault: the route answers every outage point event with nothing, so an obligation open at its
outage point never joins an outage item and nothing reaches a person by its deadline. It is the
acceptance's `skipOutage` (`Cores/Acceptance/RouteSkipsOutage.lean` on `infra-6532/accept-workflow`).
`workflow_outage_item_holds` refutes it: at the outage point of the implementer's obligation, the
entry stays in no outage item.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

def stepSkipsOutage (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage then (s, [])
  else stepWorkflow l s e

theorem skips_outage_breaks_workflow_outage_item_holds : ¬ WorkflowOutageHolds stepSkipsOutage := by
  intro h
  have hinv : OutageInv delivering.table := by unfold OutageInv; decide
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hat : x.outagePoint ≤ (2010100 : Core.Time) := by
    have hm : (find? owedID delivering.table.entries).map (fun x => decide (x.outagePoint ≤ 2010100)) =
        some true := by decide
    rw [hx] at hm
    simpa using hm
  obtain ⟨⟨x', hx', -, hne, -⟩, -⟩ :=
    (h defaultLimits delivering outageDue owedTable_inv hinv).2.1 x rfl rfl rfl hx (by decide) hat
  have hout : (find? owedID (stepSkipsOutage defaultLimits delivering outageDue).1.table.entries).map
      (·.outage) = some 0 := by decide
  have hx'' : find? owedID (stepSkipsOutage defaultLimits delivering outageDue).1.table.entries = some x' := hx'
  rw [hx''] at hout
  exact hne (Option.some.inj hout)

/--
info: 'Daemon.Faults.skips_outage_breaks_workflow_outage_item_holds' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms skips_outage_breaks_workflow_outage_item_holds

end Daemon.Faults
