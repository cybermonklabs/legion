import Cores.Daemon.TableWitnesses

/-! Planted fault: the controller point marks the controller told and emits nothing. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropControllerNotice (l : Limits) (t : Table) (e : TableEvent) :
    Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "controller_notice"))

theorem drop_controller_notice_breaks_effects_emitted :
    ¬ EffectsEmitted stepDropControllerNotice := by
  rintro ⟨-, -, hcontroller, -⟩
  have := hcontroller defaultLimits
    (stateAt stepDropControllerNotice defaultLimits [openEvent 1000 (deliver task)] 1)
    (pointEvent 2001000 task pointController) (newEntry defaultLimits 1000 121000 (deliver task))
    (by decide) (by decide) (by decide) (by decide) (by decide)
  revert this
  decide

/--
info: 'Daemon.Faults.drop_controller_notice_breaks_effects_emitted' depends on axioms: [propext]
-/
#guard_msgs in #print axioms drop_controller_notice_breaks_effects_emitted

end Daemon.Faults
