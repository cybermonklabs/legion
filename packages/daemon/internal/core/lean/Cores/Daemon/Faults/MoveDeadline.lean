import Cores.Daemon.TableWitnesses

/-! Planted fault: a work point event moves its entry's deadline, as a timer re-armed at a notice
would. -/

namespace Daemon.Faults

open Daemon.Witness

def stepMoveDeadline (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if e.kind = "point" ∧ e.point = pointWork then
    ({ r.1 with entries := r.1.entries.map fun x =>
        if x.id = e.ref then { x with deadline := x.deadline + 1 } else x }, r.2)
  else r

def moveDeadlineRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 121000 task pointWork]

theorem move_deadline_breaks_obligation_kept : ¬ Kept stepMoveDeadline := by
  rintro ⟨hkept, -⟩
  have hx : find? task (stateAt stepMoveDeadline defaultLimits moveDeadlineRun 1).entries =
      some (newEntry defaultLimits 1000 121000 (deliver task)) := by decide
  have hmoved : find? task (stepMoveDeadline defaultLimits (stateAt stepMoveDeadline defaultLimits
      moveDeadlineRun 1) (pointEvent 121000 task pointWork)).1.entries =
      some { newEntry defaultLimits 1000 121000 (deliver task) with
        deadline := 3891001, workDue := true } := by decide
  rcases (hkept defaultLimits _ (pointEvent 121000 task pointWork) task _ hx).1 with
      ⟨x', hx', hfix⟩ | ⟨hnone, -⟩
  · rw [hmoved] at hx'
    cases hx'
    revert hfix
    decide
  · rw [hmoved] at hnone
    cases hnone

/-- info: 'Daemon.Faults.move_deadline_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms move_deadline_breaks_obligation_kept

end Daemon.Faults
