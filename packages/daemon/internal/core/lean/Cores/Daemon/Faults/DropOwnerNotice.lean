import Cores.Daemon.TableWitnesses

/-! Planted fault: an owner check marks the owner told and emits nothing, so no one is told. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropOwnerNotice (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "owner_notice"))

def dueRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 121000 task pointWork]

theorem drop_owner_notice_breaks_effects_emitted : ¬ EffectsEmitted stepDropOwnerNotice := by
  rintro ⟨-, howner, -⟩
  have := howner defaultLimits (stateAt stepDropOwnerNotice defaultLimits dueRun 2)
    (ownerCheckEvent 121000 task)
    { newEntry defaultLimits 1000 121000 (deliver task) with workDue := true }
    (by decide) (by decide) (by decide) (by decide) (by decide)
  revert this
  decide

/-- info: 'Daemon.Faults.drop_owner_notice_breaks_effects_emitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_owner_notice_breaks_effects_emitted

end Daemon.Faults
