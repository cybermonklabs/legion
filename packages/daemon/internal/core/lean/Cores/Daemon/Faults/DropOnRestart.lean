import Cores.Daemon.TableWitnesses

/-! Planted fault: an event of the restart's word, which the table does not take
(`table.go:33-34`), drops the last entry, as if it lived only in memory. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then ({ t with entries := t.entries.dropLast }, []) else stepTable l t e

def dropOnRestartRun : List TableEvent := [openEvent 1000 (deliver task), restartWord 2000]

theorem drop_on_restart_breaks_obligation_kept : ¬ Kept stepDropOnRestart := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepDropOnRestart defaultLimits
      (alone stepDropOnRestart defaultLimits dropOnRestartRun) 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  rcases (hkept defaultLimits _ (restartWord 2000) task _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hend⟩
  · have hgone : find? task (stepDropOnRestart defaultLimits (stateAt stepDropOnRestart
        defaultLimits (alone stepDropOnRestart defaultLimits dropOnRestartRun) 1)
        (restartWord 2000)).1.entries = none := by decide
    rw [hgone] at hx'
    cases hx'
  · revert hend
    decide

/-- The control: at the same event of the restart's word the copy keeps `task`, where the fault
drops it. -/
theorem drop_on_restart_control :
    (find? task (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits dropOnRestartRun) 1) (restartWord 2000)).1.entries).isSome =
      true ∧
    find? task (stepDropOnRestart defaultLimits (stateAt stepDropOnRestart defaultLimits
      (alone stepDropOnRestart defaultLimits dropOnRestartRun) 1) (restartWord 2000)).1.entries =
      none := by
  decide

/-- info: 'Daemon.Faults.drop_on_restart_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_on_restart_breaks_obligation_kept
/-- info: 'Daemon.Faults.drop_on_restart_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_on_restart_control

end Daemon.Faults
