import Cores.Daemon.TableWitnesses

/-! Planted fault: the work point marks its entry and emits nothing, so the core that opened it never
hears of it, and its owner is never checked. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropWorkPoint (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "work_point"))

theorem drop_work_point_breaks_effects_emitted : ¬ EffectsEmitted stepDropWorkPoint := by
  rintro ⟨hwork, -⟩
  have := hwork defaultLimits
    (stateAt stepDropWorkPoint defaultLimits [openEvent 1000 (deliver task)] 1)
    (pointEvent 121000 task pointWork) (newEntry defaultLimits 1000 121000 (deliver task))
    (by decide) (by decide) (by decide) (by decide) (by decide) (by decide) (by decide)
  revert this
  decide

/-- info: 'Daemon.Faults.drop_work_point_breaks_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_work_point_breaks_effects_emitted

end Daemon.Faults
