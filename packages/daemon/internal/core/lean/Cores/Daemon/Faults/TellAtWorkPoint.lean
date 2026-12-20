import Cores.Daemon.TableWitnesses

/-! Planted fault: the work point tells the owner itself, before the core that opened the entry has
its step, so a wait its core would end at the work point still tells its owner. -/

namespace Daemon.Faults

open Daemon.Witness

def stepTellAtWorkPoint (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "point" ∧ e.point = pointWork then
    let told := stepOwnerCheck r.1 e.ref
    (told.1, r.2 ++ told.2)
  else r

def tellRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 121000 task pointWork]

def toldOwner : TableEffect := { id := 5, kind := "owner_notice", ref := task, to := architect }

theorem tell_at_work_point_breaks_owner_told_at_check :
    ¬ OwnerToldAtCheck stepTellAtWorkPoint := by
  intro h
  obtain ⟨ev, hev, hcheck, -⟩ := h defaultLimits tellRun 1 toldOwner (by decide) rfl
  have hpoint : tellRun[1]? = some (pointEvent 121000 task pointWork) := rfl
  rw [hpoint] at hev
  cases hev
  revert hcheck
  decide

/-- info: 'Daemon.Faults.tell_at_work_point_breaks_owner_told_at_check' depends on axioms: [propext] -/
#guard_msgs in #print axioms tell_at_work_point_breaks_owner_told_at_check

end Daemon.Faults
