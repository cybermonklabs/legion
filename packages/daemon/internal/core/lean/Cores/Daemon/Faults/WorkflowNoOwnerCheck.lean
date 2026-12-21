import Cores.Daemon.WorkflowProofs
import Cores.Daemon.Faults.WorkflowCompare

/-!
The planted comparison fault of `Faults/WorkflowCompare.lean`, a route that gives the table no owner
check after the core's step at a work point, refutes `workflow_owner_told_at_check`: at the work
point of the implementer's obligation no one is told.
-/

namespace Daemon.Faults

open Daemon.WorkflowWitness

theorem no_owner_check_breaks_workflow_owner_told_at_check :
    ¬ WorkflowOwnerTold WorkflowCompare.stepNoOwnerCheck := by
  intro h
  have hx : find? owedID delivering.table.entries ≠ none := by decide
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hdue : x.deliveryPoint ≤ (120100 : Core.Time) ∧ x.workDue = false ∧ x.ownerTold = false := by
    have hm : (find? owedID delivering.table.entries).map (fun x => decide (x.deliveryPoint ≤ 120100) &&
        !x.workDue && !x.ownerTold) = some true := by decide
    rw [hx] at hm
    simp only [Option.map_some, Option.some.injEq, Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true'] at hm
    exact ⟨hm.1.1, hm.1.2, hm.2⟩
  have hnot : ¬ EndedByCore delivering workDue owedID := by decide
  obtain ⟨f, hf, -, hk, -⟩ := ((h defaultLimits delivering workDue owedTable_inv).1 x rfl rfl rfl hx (by decide)
    hdue.1 hdue.2.1 hdue.2.2).2 hnot
  have hnone : (WorkflowCompare.stepNoOwnerCheck defaultLimits delivering workDue).2.all
      (fun f => f.table.kind != "owner_notice") = true := by decide
  have := List.all_eq_true.mp hnone f hf
  rw [hk] at this
  exact absurd this (by decide)

/--
info: 'Daemon.Faults.no_owner_check_breaks_workflow_owner_told_at_check' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_owner_check_breaks_workflow_owner_told_at_check

end Daemon.Faults
