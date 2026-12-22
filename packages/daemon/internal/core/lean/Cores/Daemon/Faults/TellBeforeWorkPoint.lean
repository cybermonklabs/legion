import Cores.Daemon.TableWitnesses

/-! Planted fault: an owner check tells the owner of an entry whose work point has not come. -/

namespace Daemon.Faults

open Daemon.Witness

def stepTellBeforeWorkPoint (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "owner_check" then
    match find? e.ref t.entries with
    | some x =>
      if x.ownerTold = false then
        emit { t with entries := put e.ref { x with ownerTold := true } t.entries } []
          { kind := "owner_notice", ref := e.ref, to := x.owner }
      else (t, [])
    | none => (t, [])
  else stepTable l t e

def earlyCheckRun : List TableEvent := [openEvent 1000 (deliver task), ownerCheckEvent 1000 task]

def toldEarly : TableEffect := { id := 4, kind := "owner_notice", ref := task, to := architect }

theorem tell_before_work_point_breaks_owner_told_at_check :
    ¬ OwnerToldAtCheck stepTellBeforeWorkPoint := by
  intro h
  obtain ⟨-, -, -, -, -, ⟨-, -, i, _, ep, hi, hep, hpoint, -⟩, -⟩ :=
    h defaultLimits (alone stepTellBeforeWorkPoint defaultLimits earlyCheckRun) 1 toldEarly
      (by decide) rfl
  obtain rfl : i = 0 := by omega
  have hopen : (alone stepTellBeforeWorkPoint defaultLimits earlyCheckRun)[0]? =
      some (OutageRow.empty, openEvent 1000 (deliver task)) := by decide
  rw [hopen] at hep
  cases hep
  revert hpoint
  decide

/-- The control: at the owner check before `task`'s work point the copy answers nothing, where the
fault tells the architect. -/
theorem tell_before_work_point_control :
    effectsAt stepTable defaultLimits (alone stepTable defaultLimits earlyCheckRun) 1 = [] ∧
    effectsAt stepTellBeforeWorkPoint defaultLimits
      (alone stepTellBeforeWorkPoint defaultLimits earlyCheckRun) 1 = [toldEarly] := by
  decide

/--
info: 'Daemon.Faults.tell_before_work_point_breaks_owner_told_at_check' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms tell_before_work_point_breaks_owner_told_at_check
/-- info: 'Daemon.Faults.tell_before_work_point_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms tell_before_work_point_control

end Daemon.Faults
