import Cores.Daemon.TableWitnesses

/-!
Planted fault: an alert before the alert point. The step alerts the issue at any point event of an
entry's alert point, also one that comes before the point, as a runner that sends a point event
early would have it. R7, version of 2026-12-19: "The alert point is the deadline minus 2r. If the
obligation is still open, the step writes it on its issue". `alert_once` refutes it (its second
clause: every alert answers an event at or after its entry's alert point).
-/

namespace Daemon.Faults.AlertEarly

open Daemon Daemon.Witness

def stepAlertEarly (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "point" ∧ e.point = pointAlert then
    match find? e.ref t.entries with
    | some x =>
      if x.alerted = false then
        emit { t with entries := put e.ref { x with alerted := true } t.entries } []
          { kind := "issue_alert", ref := e.ref }
      else (t, [])
    | none => (t, [])
  else stepTable l t e

/-- `task`'s obligation, opened at 1000, whose alert point is 2001000. -/
def holding : Table :=
  stateAt stepAlertEarly defaultLimits
    (alone stepAlertEarly defaultLimits [openEvent 1000 (deliver task)]) 1
/-- A point event of its alert point 1000 ms before the point. -/
def earlyAlert : TableEvent := pointEvent 2000000 task pointAlert

theorem alert_early_breaks_alert_once : ¬ AlertOnce stepAlertEarly := by
  rintro ⟨-, h2, -⟩
  obtain ⟨-, -, -, -, x, hx, hat, -⟩ := h2 defaultLimits holding earlyAlert
    { id := 4, kind := "issue_alert", ref := task } (by decide) rfl
  have hm : find? task holding.entries = some (newEntry defaultLimits 1000 121000 (deliver task)) := by
    decide
  have hxx : x = newEntry defaultLimits 1000 121000 (deliver task) :=
    Option.some.inj (hx.symm.trans hm)
  subst hxx
  revert hat
  decide

/-- Control: before the alert point the copy alerts nothing and this step alerts the issue; at the
alert point the copy alerts it. -/
theorem alert_early_control :
    (stepTable defaultLimits holding earlyAlert).2 = [] ∧
    (stepAlertEarly defaultLimits holding earlyAlert).2.map (·.kind) = ["issue_alert"] ∧
    (stepTable defaultLimits holding (pointEvent 2001000 task pointAlert)).2.map (·.kind) =
      ["issue_alert"] := by
  decide

/-- info: 'Daemon.Faults.AlertEarly.alert_early_breaks_alert_once' depends on axioms: [propext] -/
#guard_msgs in #print axioms alert_early_breaks_alert_once
/-- info: 'Daemon.Faults.AlertEarly.alert_early_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms alert_early_control

end Daemon.Faults.AlertEarly
