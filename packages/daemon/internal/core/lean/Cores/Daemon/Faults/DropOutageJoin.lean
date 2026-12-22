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
    (stateAt stepDropOutageJoin defaultLimits
      (alone stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)]) 1)
    (pointEvent 2011000 task pointOutage) (newEntry defaultLimits 1000 121000 (deliver task))
    (by decide) (by decide) (by decide) (by decide) (by decide)
  have hnone : (stepDropOutageJoin defaultLimits
      (stateAt stepDropOutageJoin defaultLimits
        (alone stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)]) 1)
      (pointEvent 2011000 task pointOutage)).2 = [] := by decide
  rw [hnone] at h
  cases h

/-- The control: at `task`'s outage point both put it in item 1; the copy answers `outage_join` of
item 1, where the fault answers nothing. -/
theorem drop_outage_join_control :
    (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1)
      (pointEvent 2011000 task pointOutage)).2.map (fun f => (f.kind, f.item)) =
      [("outage_join", 1)] ∧
    (find? task (stepDropOutageJoin defaultLimits (stateAt stepDropOutageJoin defaultLimits
      (alone stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)]) 1)
      (pointEvent 2011000 task pointOutage)).1.entries).map (·.outage) = some 1 ∧
    (stepDropOutageJoin defaultLimits (stateAt stepDropOutageJoin defaultLimits
      (alone stepDropOutageJoin defaultLimits [openEvent 1000 (deliver task)]) 1)
      (pointEvent 2011000 task pointOutage)).2 = [] := by
  decide

/-- info: 'Daemon.Faults.drop_outage_join_breaks_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_outage_join_breaks_effects_emitted
/-- info: 'Daemon.Faults.drop_outage_join_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_outage_join_control

end Daemon.Faults
