import Lean
import Cores.PlanAlign.Faults.SplitRunningRoleChange
import Cores.PlanAlign.Witnesses

open Lean Elab Command

run_cmd do
  let allowed := #[``propext, ``Classical.choice, ``Quot.sound]
  for thm in #[``Cores.PlanAlign.align_previous, ``Cores.PlanAlign.align_next,
      ``Cores.PlanAlign.align_anchor_mem,
      ``Cores.PlanAlign.anchors_common, ``Cores.PlanAlign.anchors_optimal,
      ``Cores.PlanAlign.anchors_unique, ``Cores.PlanAlign.lexEarlier_iff_lt,
      ``Cores.PlanAlign.anchors_match, ``Cores.PlanAlign.gap_rule,
      ``Cores.PlanAlign.anchors_ordered,
      ``Cores.PlanAlign.Anchors.Cases.case_old_index, ``Cores.PlanAlign.Anchors.Cases.case_new_index,
      ``Cores.PlanAlign.Anchors.Cases.case_length, ``Cores.PlanAlign.Anchors.Cases.case_running,
      ``Cores.PlanAlign.Anchors.Cases.case_started,
      ``Cores.PlanAlign.Anchors.Cases.case_running_counts_as_started,
      ``Cores.PlanAlign.running_wins_crossed_anchors, ``Cores.PlanAlign.gap_pairs_first_not_running,
      ``Cores.PlanAlign.Faults.SplitRunningRoleChange.running_role_change_retains_attempt,
      ``Cores.PlanAlign.Faults.SplitRunningRoleChange.split_running_role_change_refuted] do
    let axioms ← collectAxioms thm
    for axiomName in axioms do
      unless allowed.contains axiomName do
        throwError "{thm} uses unexpected axiom {axiomName}"
