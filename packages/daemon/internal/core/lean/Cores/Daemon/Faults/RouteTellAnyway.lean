import Cores.Daemon.Faults.WorkflowStart

/-!
Planted fault (acceptance D7, `Cores/Acceptance/Daemon/RouteTellsAfterCoreEnd.lean`): at a work point
event where the step told nobody, so the core's answer ended the entry, the route tells the owner
anyway. `workflow_owner_told_at_check` refutes it on the free run of `Faults/WorkflowStart.lean`: the
core closes the start as started at its work point, and the route still tells the architect.
-/

namespace Daemon.Faults.RouteTellAnyway

open Daemon Daemon.Faults.WorkflowStart

def toldInStep (fs : List WorkflowEffect) : Bool :=
  fs.any fun f => f.part == partTable && f.table.kind == "owner_notice"

/-- The normal entry of a work point event the step answered without telling its owner. -/
def tellCase (s : WorkflowState) (e : WorkflowEvent) (fs : List WorkflowEffect) : Option Entry :=
  match find? e.table.ref s.table.entries with
  | some x =>
    if e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
        ¬ WorkOnlyKind e.table.ref.kind ∧ x.deliveryPoint ≤ e.table.at_ ∧
        x.workDue = false ∧ x.ownerTold = false ∧ toldInStep fs = false then
      some x
    else none
  | none => none

def tellAnyway (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  match tellCase s e (stepWorkflow l s e).2 with
  | some x =>
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2 ++
      [ofTable { id := (stepWorkflow l s e).1.table.lastEffect + 1, kind := "owner_notice",
                 ref := e.table.ref, to := x.owner }])
  | none => stepWorkflow l s e

theorem tell_anyway_breaks_workflow_owner_told_at_check : ¬ WorkflowOwnerTold tellAnyway := by
  intro h
  have hf : ∃ f ∈ (tellAnyway defaultLimits freeSt point).2, f.part = partTable ∧
      f.table.kind = "owner_notice" ∧ f.table.ref = ref := by decide +kernel
  obtain ⟨f, hf, hp, hk, hr⟩ := hf
  obtain ⟨-, -, -, -, hnot, -⟩ := (h defaultLimits freeSt point free_inv).2 f hf hp hk
  exact hnot (by rw [hr]; exact free_point_ends_start_tells_no_one.2.1)

/-- Control: on the free run's work point the copy tells no one and `tellAnyway` tells the
architect of the start the core closed. -/
theorem tell_anyway_control :
    toldInStep (stepWorkflow defaultLimits freeSt point).2 = false ∧
    ((tellAnyway defaultLimits freeSt point).2.filter fun f =>
      f.part == partTable && f.table.kind == "owner_notice").map (fun f => (f.table.ref, f.table.to)) =
      [(ref, owner)] := by
  decide +kernel

/--
info: 'Daemon.Faults.RouteTellAnyway.tell_anyway_breaks_workflow_owner_told_at_check' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tell_anyway_breaks_workflow_owner_told_at_check
/-- info: 'Daemon.Faults.RouteTellAnyway.tell_anyway_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_anyway_control

end Daemon.Faults.RouteTellAnyway
