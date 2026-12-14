import Cores.Daemon.TableWitnesses

/-! Planted fault: the work point prunes its entry, which has not ended. -/

namespace Daemon.Faults

open Daemon.Witness

def stepPruneUnended (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "point" ∧ e.point = pointWork then prune t e.ref else stepTable l t e

def pruneRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 121000 task pointWork]

theorem prune_unended_breaks_obligation_kept : ¬ Kept stepPruneUnended := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepPruneUnended defaultLimits pruneRun 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  rcases (hkept defaultLimits _ (pointEvent 121000 task pointWork) task _ hx).1 with
      ⟨x', hx', -⟩ | ⟨-, hperm⟩
  · have hgone : find? task (stepPruneUnended defaultLimits (stateAt stepPruneUnended defaultLimits
        pruneRun 1) (pointEvent 121000 task pointWork)).1.entries = none := by decide
    rw [hgone] at hx'
    cases hx'
  · simp only [PermittedEnd] at hperm
    revert hperm
    decide

/-- info: 'Daemon.Faults.prune_unended_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms prune_unended_breaks_obligation_kept

end Daemon.Faults
