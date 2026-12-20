import Cores.Daemon.TableWitnesses

namespace Daemon.Faults

open Daemon.Witness

/-- Fault: a Close prunes an entry without checking whether the outcome belongs to its kind. -/
def acceptAnyOutcome (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "close" then prune t (closeID e.close) else stepTable l t e

def invalidOutcomeClose : TableEvent := closeEvent 2000 ⟨"step", "LEG-7", 3, Core.Started⟩

theorem accept_invalid_outcome_breaks_kept : ¬ Kept acceptAnyOutcome := by
  rintro ⟨-, -, -, hrefused, -⟩
  have result := hrefused defaultLimits
    (stateAt acceptAnyOutcome defaultLimits [openEvent 1000 (deliver task)] 1)
    invalidOutcomeClose rfl (by decide)
  revert result
  decide

/-- info: 'Daemon.Faults.accept_invalid_outcome_breaks_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms accept_invalid_outcome_breaks_kept

end Daemon.Faults
