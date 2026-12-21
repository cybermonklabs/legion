import Cores.Daemon.TableWitnesses

/-! Planted fault: the alert point marks the entry alerted and emits nothing, so its issue is never
alerted. (It was `DropControllerNotice`, the controller point's drop, before the controller point
became the alert point.) -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropAlert (l : Limits) (t : Table) (e : TableEvent) :
    Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "issue_alert"))

theorem drop_alert_breaks_effects_emitted :
    ¬ EffectsEmitted stepDropAlert := by
  rintro ⟨-, -, halert, -⟩
  have := halert defaultLimits
    (stateAt stepDropAlert defaultLimits [openEvent 1000 (deliver task)] 1)
    (pointEvent 2001000 task pointAlert) (newEntry defaultLimits 1000 121000 (deliver task))
    (by decide) (by decide) (by decide) (by decide) (by decide) (by decide)
  revert this
  decide

/--
info: 'Daemon.Faults.drop_alert_breaks_effects_emitted' depends on axioms: [propext]
-/
#guard_msgs in #print axioms drop_alert_breaks_effects_emitted

end Daemon.Faults
