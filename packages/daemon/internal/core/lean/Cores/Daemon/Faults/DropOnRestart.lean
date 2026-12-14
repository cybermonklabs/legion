import Cores.Daemon.TableWitnesses

/-! Planted fault: a restart drops the last entry, as if it lived only in memory. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then ({ t with entries := t.entries.dropLast }, []) else stepTable l t e

def dropOnRestartRun : List TableEvent := [openEvent 1000 (deliver task), restartEvent 2000]

theorem drop_on_restart_breaks_obligation_kept : ¬ Kept stepDropOnRestart := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepDropOnRestart defaultLimits dropOnRestartRun 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  rcases (hkept defaultLimits _ (restartEvent 2000) task _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hperm⟩
  · have hgone : find? task (stepDropOnRestart defaultLimits (stateAt stepDropOnRestart
        defaultLimits dropOnRestartRun 1) (restartEvent 2000)).1.entries = none := by decide
    rw [hgone] at hx'
    cases hx'
  · simp only [PermittedEnd] at hperm
    revert hperm
    decide

/-- info: 'Daemon.Faults.drop_on_restart_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_on_restart_breaks_obligation_kept

end Daemon.Faults
