import Cores.Daemon.Faults.LateOutagePoint

/-!
Planted fault `late-outage-point` (the outage point is the deadline itself, with no runner allowance
r before it) against `deadline_met`'s cover over the integers, `deadline_met_int64`. The ask it
answers is far below the largest `Int64`, so the bound holds, and the runner's point event r after
it comes after the deadline.
-/

namespace Daemon.Faults

open Daemon.Witness

theorem late_outage_point_breaks_deadline_met_int64 : ¬ DeadlineMetInt64 stepLateOutagePoint := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits (alone stepLateOutagePoint defaultLimits lateRun) 0 1
    askedOutage OutageRow.empty (pointEvent 2031000 task pointOutage) (by decide) rfl rfl
    (by decide) (by decide) rfl rfl rfl (by decide) (by decide) (by decide)
  have hfound : find? askedOutage.ref (stateAt stepLateOutagePoint defaultLimits
      (alone stepLateOutagePoint defaultLimits lateRun) (0 + 1)).entries =
      some { newEntry defaultLimits 1000 121000 (deliver task) with outagePoint := 2021000 } := by
    decide
  rw [hfound] at hx
  cases hx
  revert hby
  decide

def isOutageAsk (a : TableEffect) : Bool := a.kind == "ask_point" && a.point == pointOutage

/-- Control: on the same Open the copy asks for the outage point r before the deadline 2021000 and
the fault at the deadline; that ask plus r is below the largest `Int64`. -/
theorem late_outage_point_int64_control :
    ((effectsAt stepTable defaultLimits (alone stepTable defaultLimits lateRun) 0).filter
      isOutageAsk).map (·.at_) = [2011000] ∧
    ((effectsAt stepLateOutagePoint defaultLimits (alone stepLateOutagePoint defaultLimits lateRun)
      0).filter isOutageAsk).map (·.at_) = [2021000] ∧
    askedOutage.at_.toInt + defaultLimits.runner.toInt ≤ Int64.maxValue.toInt := by
  decide

/--
info: 'Daemon.Faults.late_outage_point_breaks_deadline_met_int64' depends on axioms: [propext]
-/
#guard_msgs in #print axioms late_outage_point_breaks_deadline_met_int64
/-- info: 'Daemon.Faults.late_outage_point_int64_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms late_outage_point_int64_control

end Daemon.Faults
