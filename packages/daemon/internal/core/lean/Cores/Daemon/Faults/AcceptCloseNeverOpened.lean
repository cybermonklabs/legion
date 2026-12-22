import Cores.Daemon.TableWitnesses

/-! Planted fault: a Close of an episode the table never opened is ignored, as a late one is,
instead of refused. -/

namespace Daemon.Faults

open Daemon.Witness

def stepAcceptCloseNeverOpened (l : Limits) (t : Table) (e : TableEvent) :
    Table × List TableEffect :=
  if e.kind = "close" ∧ find? (closeID e.close) t.entries = none then (t, []) else stepTable l t e

def neverOpened : TableEvent := closeEvent 2000 ⟨"step", "LEG-7", 5, "delivered"⟩

def neverOpenedRun : List TableEvent := [openEvent 1000 (deliver task)]

theorem accept_close_never_opened_breaks_obligation_kept :
    ¬ Kept stepAcceptCloseNeverOpened := by
  rintro ⟨-, -, -, -, hunheld, -⟩
  have := (hunheld defaultLimits (stateAt stepAcceptCloseNeverOpened defaultLimits
    (alone stepAcceptCloseNeverOpened defaultLimits neverOpenedRun) 1)
    neverOpened ⟨"step", "LEG-7", 5⟩ (Or.inl ⟨rfl, rfl, by decide⟩) (by decide)).2 (by decide)
  revert this
  decide

/-- The control: at the same Close, above `task`'s Highest with no entry, the copy answers
`refuse_end`, where the fault answers nothing. -/
theorem accept_close_never_opened_control :
    (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits neverOpenedRun) 1) neverOpened).2.map (·.kind) =
      ["refuse_end"] ∧
    (stepAcceptCloseNeverOpened defaultLimits (stateAt stepAcceptCloseNeverOpened defaultLimits
      (alone stepAcceptCloseNeverOpened defaultLimits neverOpenedRun) 1) neverOpened).2 = [] := by
  decide

/--
info: 'Daemon.Faults.accept_close_never_opened_breaks_obligation_kept' depends on axioms: [propext]
-/
#guard_msgs in #print axioms accept_close_never_opened_breaks_obligation_kept
/-- info: 'Daemon.Faults.accept_close_never_opened_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms accept_close_never_opened_control

end Daemon.Faults
