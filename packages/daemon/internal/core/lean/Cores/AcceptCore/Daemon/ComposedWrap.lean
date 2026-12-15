import Cores.Daemon.WorkflowRun

/-!
# C2 at the composed step: `workflow_deadline_met` says nothing once the outage point plus r wraps

`table.go:48-49`: "The proofs hold for every value" of `Limits`. `WorkflowDeadlineMet` reads the
runner allowance in `Int64` (`a.table.at_ ≤ ev.table.at_ ≤ a.table.at_ + l.runner`,
`WorkflowRun.lean:55`). The table's statement names this bound (README:106,
`deadline_met_int64`); the composed one does not (README:83), and no `workflow_deadline_met_int64`
exists.

`bigDeliver` is the default limits with a deliver work limit near the largest `Int64`. The
planner's pass asks for the implementer's outage point at a time whose sum with r wraps below it
(`wrapped_window_empty`): no runner time lies in the allowance window, so `workflow_deadline_met`
holds of every route for this entry; and the deadline the step stores has wrapped below the
creation time (`wrapped_deadline`).
-/

namespace AccCore.ComposedWrap

open Daemon Core WorkflowWitness

def bigDeliver : Limits := { defaultLimits with workDeliver := 9223372036851010000 }

theorem wrapped_window_empty :
    ∃ a ∈ wfEffectsAt stepWorkflow bigDeliver opening [passed] 0,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      a.table.at_ + bigDeliver.runner < a.table.at_ := by
  decide

theorem no_time_in_window (a : WorkflowEffect) (h : a.table.at_ + bigDeliver.runner < a.table.at_) :
    ∀ t : Time, ¬ (a.table.at_ ≤ t ∧ t ≤ a.table.at_ + bigDeliver.runner) := by
  rintro t ⟨h1, h2⟩
  exact Int64.lt_irrefl (Int64.lt_of_le_of_lt h1 (Int64.lt_of_le_of_lt h2 h))

theorem wrapped_deadline :
    (stepWorkflow bigDeliver opening passed).1.table.entries.map (fun x => decide (x.deadline < x.created)) =
      [true] := by
  decide

/-- info: 'AccCore.ComposedWrap.wrapped_window_empty' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrapped_window_empty
/-- info: 'AccCore.ComposedWrap.no_time_in_window' depends on axioms: [propext] -/
#guard_msgs in #print axioms no_time_in_window
/-- info: 'AccCore.ComposedWrap.wrapped_deadline' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrapped_deadline

end AccCore.ComposedWrap
