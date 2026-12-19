import Cores.Daemon.TableWitnesses

/-! Planted fault: a Moot whose By names no withdrawing event is ignored in silence, so its core
never hears that the table did not take it. -/

namespace Daemon.Faults

open Daemon.Witness

def stepIgnoreBadMoot (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "moot" ∧ withdrawing e.moot.by_ = false then (t, []) else stepTable l t e

theorem ignore_bad_moot_breaks_obligation_kept : ¬ Kept stepIgnoreBadMoot := by
  rintro ⟨-, -, hrefused, -⟩
  have := hrefused defaultLimits
    (stateAt stepIgnoreBadMoot defaultLimits
      (alone stepIgnoreBadMoot defaultLimits [openEvent 1000 (deliver task)]) 1)
    (mootEvent 2000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩) rfl (by decide)
  revert this
  decide

/-- The control: at the same Moot, by no withdrawal, the copy answers `refuse_moot`, where the fault
answers nothing. -/
theorem ignore_bad_moot_control :
    (stepTable defaultLimits (stateAt stepTable defaultLimits
      (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1)
      (mootEvent 2000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩)).2.map (·.kind) =
      ["refuse_moot"] ∧
    (stepIgnoreBadMoot defaultLimits (stateAt stepIgnoreBadMoot defaultLimits
      (alone stepIgnoreBadMoot defaultLimits [openEvent 1000 (deliver task)]) 1)
      (mootEvent 2000 ⟨"step", "LEG-7", 3, "the reviewer answered"⟩)).2 = [] := by
  decide

/-- info: 'Daemon.Faults.ignore_bad_moot_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms ignore_bad_moot_breaks_obligation_kept
/-- info: 'Daemon.Faults.ignore_bad_moot_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms ignore_bad_moot_control

end Daemon.Faults
