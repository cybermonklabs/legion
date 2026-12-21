import Lean
import Cores.Workflow.Faults.Acquire

/-! The take-in's theorems and refuted plants rest on no axiom beyond the standard three, and on no
`sorry`: `lake build` of this module fails otherwise. -/

open Lean in
run_cmd do
  let allowed := #[``propext, ``Classical.choice, ``Quot.sound]
  for theoremName in #[``Workflow.Acquire.holdStarts_ok, ``Workflow.Acquire.holdStarts_of_find,
      ``Workflow.Acquire.take_path, ``Workflow.Acquire.take_leaves_no_started_claim,
      ``Workflow.Acquire.started_claim_refuses, ``Workflow.Acquire.started_claim_holds,
      ``Workflow.Acquire.acting_start_refuses, ``Workflow.Acquire.acting_start_holds,
      ``Workflow.Acquire.take_holds_non_acting_starts, ``Workflow.Acquire.refusal_holds_nothing,
      ``Workflow.Acquire.other_plan_refuses, ``Workflow.Acquire.own_plan_stands,
      ``Workflow.Acquire.taken_in_starts_only_selected, ``Workflow.Acquire.takenInMayStart_truth_table,
      ``Workflow.Acquire.takenInMayStart_iff, ``Workflow.Faults.Acquire.refutes_ignore_silent,
      ``Workflow.Faults.Acquire.refutes_ignore_acting, ``Workflow.Faults.Acquire.refutes_drop_held,
      ``Workflow.Faults.Acquire.refutes_ignore_plan, ``Workflow.Faults.Acquire.refutes_start_unselected,
      ``Workflow.Faults.Acquire.copy_at_plants] do
    for ax in ← collectAxioms theoremName do
      unless allowed.contains ax do
        throwError "{theoremName} depends on unapproved axiom {ax}"
