import Cores.Daemon.TableWitnesses

/-! Planted fault: the work point prunes its entry, which has not ended. -/

namespace Daemon.Faults

open Daemon.Witness

def stepPruneUnended (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "point" ∧ e.point = pointWork then
    match find? e.ref t.entries with
    | some x => prune t e.ref x
    | none => stepTable l t e
  else stepTable l t e

def pruneRun : List TableEvent := [openEvent 1000 (deliver task), pointEvent 121000 task pointWork]

theorem prune_unended_breaks_obligation_kept : ¬ Kept stepPruneUnended := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepPruneUnended defaultLimits
      (alone stepPruneUnended defaultLimits pruneRun) 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  rcases (hkept defaultLimits _ (pointEvent 121000 task pointWork) task _ hx).1 with
      ⟨x', hx', -⟩ | ⟨-, hend⟩
  · have hgone : find? task (stepPruneUnended defaultLimits (stateAt stepPruneUnended defaultLimits
        (alone stepPruneUnended defaultLimits pruneRun) 1)
        (pointEvent 121000 task pointWork)).1.entries = none := by decide
    rw [hgone] at hx'
    cases hx'
  · revert hend
    decide

/-- The control: at `task`'s work point the copy keeps it and answers `work_point`, where the fault
removes it. -/
theorem prune_unended_control :
    (find? task (stateAt stepTable defaultLimits (alone stepTable defaultLimits pruneRun)
      2).entries).isSome = true ∧
    (effectsAt stepTable defaultLimits (alone stepTable defaultLimits pruneRun) 1).map (·.kind) =
      ["work_point"] ∧
    find? task (stateAt stepPruneUnended defaultLimits (alone stepPruneUnended defaultLimits pruneRun)
      2).entries = none := by
  decide

/-- info: 'Daemon.Faults.prune_unended_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms prune_unended_breaks_obligation_kept
/-- info: 'Daemon.Faults.prune_unended_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms prune_unended_control

end Daemon.Faults
