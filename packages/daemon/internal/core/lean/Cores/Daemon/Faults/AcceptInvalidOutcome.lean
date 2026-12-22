import Cores.Daemon.TableWitnesses

namespace Daemon.Faults

open Daemon.Witness

/-- Fault: a Close prunes its entry without checking whether the outcome belongs to its kind. A
Close of an identity with no entry is the copy's. -/
def acceptAnyOutcome (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "close" then
    match find? (closeID e.close) t.entries with
    | some x => prune t (closeID e.close) x
    | none => stepTable l t e
  else stepTable l t e

def invalidOutcomeClose : TableEvent := closeEvent 2000 ⟨"step", "LEG-7", 3, Core.Started⟩

theorem accept_invalid_outcome_breaks_kept : ¬ Kept acceptAnyOutcome := by
  rintro ⟨-, -, -, hrefused, -⟩
  have result := hrefused defaultLimits
    (stateAt acceptAnyOutcome defaultLimits
      (alone acceptAnyOutcome defaultLimits [openEvent 1000 (deliver task)]) 1)
    invalidOutcomeClose rfl (by decide)
  revert result
  decide

/-- The control: at the same Close, whose outcome is not a step's, the copy keeps `task` and answers
`refuse_close`, where the fault removes it. -/
theorem accept_invalid_outcome_control :
    (find? task (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1)
      invalidOutcomeClose).1.entries).isSome = true ∧
    (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1)
      invalidOutcomeClose).2.map (·.kind) = ["refuse_close"] ∧
    find? task (acceptAnyOutcome defaultLimits (stateAt acceptAnyOutcome defaultLimits
      (alone acceptAnyOutcome defaultLimits [openEvent 1000 (deliver task)]) 1)
      invalidOutcomeClose).1.entries = none := by
  decide

/-- info: 'Daemon.Faults.accept_invalid_outcome_breaks_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms accept_invalid_outcome_breaks_kept
/-- info: 'Daemon.Faults.accept_invalid_outcome_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms accept_invalid_outcome_control

end Daemon.Faults
