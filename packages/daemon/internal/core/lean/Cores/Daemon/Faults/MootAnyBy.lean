import Cores.Daemon.TableWitnesses

/-! Planted fault: a Moot ends its entry whatever its `By` names, not only a withdrawing event. -/

namespace Daemon.Faults

open Daemon.Witness

def stepMootAnyBy (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "moot" then
    match find? (mootID e.moot) t.entries with
    | some x => prune t (mootID e.moot) x
    | none => stepTable l t e
  else stepTable l t e

def notWithdrawing : TableEvent := mootEvent 2000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩

def mootAnyByRun : List TableEvent := [openEvent 1000 (deliver task), notWithdrawing]

theorem moot_any_by_breaks_obligation_kept : ¬ Kept stepMootAnyBy := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepMootAnyBy defaultLimits
      (alone stepMootAnyBy defaultLimits mootAnyByRun) 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  rcases (hkept defaultLimits _ notWithdrawing task _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hend⟩
  · have hgone : find? task (stepMootAnyBy defaultLimits (stateAt stepMootAnyBy defaultLimits
        (alone stepMootAnyBy defaultLimits mootAnyByRun) 1) notWithdrawing).1.entries = none := by
      decide
    rw [hgone] at hx'
    cases hx'
  · revert hend
    decide

/-- The control: at the same Moot, by no withdrawal, the copy keeps `task` and answers
`refuse_moot`, where the fault removes it. -/
theorem moot_any_by_control :
    (find? task (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits mootAnyByRun) 1) notWithdrawing).1.entries).isSome = true ∧
    (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits mootAnyByRun) 1) notWithdrawing).2.map (·.kind) =
      ["refuse_moot"] ∧
    find? task (stepMootAnyBy defaultLimits (stateAt stepMootAnyBy defaultLimits
      (alone stepMootAnyBy defaultLimits mootAnyByRun) 1) notWithdrawing).1.entries = none := by
  decide

/-- info: 'Daemon.Faults.moot_any_by_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms moot_any_by_breaks_obligation_kept
/-- info: 'Daemon.Faults.moot_any_by_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms moot_any_by_control

end Daemon.Faults
