import Lean.Elab.Command
import Lean.Util.CollectAxioms
import Cores.Workflow.ChildWaitMove
import Cores.Workflow.MigratedTerminal
import Cores.Workflow.NoObsoleteHold
import Cores.Workflow.Faults.HoldCutover
import Cores.Workflow.Faults.HoldLinger

open Lean

/- This audit enumerates the staged native wait, migration, and hold controls. It does not
    certify the broader progress or Joins modules. -/
run_cmd do
  let allowed := #[``propext, ``Classical.choice, ``Quot.sound]
  let planted ← collectAxioms ``sorryAx
  unless planted.contains ``sorryAx && !(planted.all allowed.contains) do
    throwError "axiom collector did not reject its sorryAx control"
  let positive ← collectAxioms ``Nat.add_comm
  unless positive.all allowed.contains do
    throwError "ordinary arithmetic control uses an unapproved axiom"
  let names := #[
    ``Workflow.ChildWaitMove.holdsStart_sets_move,
    ``Workflow.ChildWaitMove.holdsStart_words,
    ``Workflow.ChildWaitMove.retell_after_hold,
    ``Workflow.ChildWaitMove.deleted_retro_shape_refuted,
    ``Workflow.MigratedTerminal.entered_delivery,
    ``Workflow.MigratedTerminal.entered_run,
    ``Workflow.MigratedTerminal.missing_owed_refuted,
    ``Workflow.MigratedTerminal.stale_terminal_wait_refuted,
    ``Workflow.MigratedTerminal.stale_promotion_veto_refuted,
    ``Workflow.NoObsoleteHold.explicit_start_no_child_wait,
    ``Workflow.NoObsoleteHold.own_merged_start_no_child_wait,
    ``Workflow.NoObsoleteHold.saved_child_start_not_standing,
    ``Workflow.Faults.HoldLinger.witness,
    ``Workflow.Faults.HoldLinger.control,
    ``Workflow.Faults.HoldLinger.plant_refuted,
    ``Workflow.Faults.HoldCutover.unrelated_terminal_child_refuted,
    ``Workflow.Faults.HoldCutover.blanket_child_veto_refuted,
    ``Workflow.Faults.HoldCutover.resting_root_veto_refuted,
    ``Workflow.Faults.HoldCutover.terminal_occupant_refuted,
    ``Workflow.Faults.HoldCutover.generic_held_loader_refuted,
    ``Workflow.Faults.HoldCutover.stop_unreturned_refuted,
    ``Workflow.Faults.HoldCutover.selected_wait_withdrawal,
    ``Workflow.Faults.HoldCutover.other_wait_withdrawal_refuted,
    ``Workflow.Faults.HoldCutover.stopped_report_reads_held]
  unless names.size == 24 && names.toList.eraseDups.length == names.size do
    throwError "expected 24 distinct native hold declarations"
  let env ← getEnv
  for name in names do
    unless env.contains name do
      throwError "missing declaration {name}"
    let axioms ← collectAxioms name
    for dependency in axioms do
      unless allowed.contains dependency do
        throwError "{name} depends on unexpected axiom {dependency}"
