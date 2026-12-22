import Cores.Daemon.TableWitnesses

/-! Planted fault: the outage point puts the entry in an outage item and emits nothing, so the item's
record never names it. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropOutageJoin (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "outage_join"))

theorem drop_outage_join_breaks_effects_emitted : ¬ EffectsEmitted stepDropOutageJoin := by
  rintro ⟨-, -, -, houtage, -⟩
  obtain ⟨k, -, -, h⟩ := houtage defaultLimits
    (stateAt stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)] 1)
    (pointEvent 2011000 task pointOutage) (newEntry defaultLimits 1000 121000 (deliver task))
    (by decide) (by decide) (by decide) (by decide) (by decide) (by decide)
  have hnone : (stepDropOutageJoin defaultLimits
      (stateAt stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)] 1)
      (pointEvent 2011000 task pointOutage)).2 = [] := by decide
  rw [hnone] at h
  cases h

/-- info: 'Daemon.Faults.drop_outage_join_breaks_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_outage_join_breaks_effects_emitted

end Daemon.Faults
