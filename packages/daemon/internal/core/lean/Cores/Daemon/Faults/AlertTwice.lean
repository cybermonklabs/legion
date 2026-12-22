import Cores.Daemon.TableWitnesses

/-!
Planted fault: a second alert for one obligation. The step alerts the issue at every point event of
an entry's alert point at or after it, whatever its mark, so a runner that repeats the event (R8:
"A retry of an applied event changes nothing") posts twice in #fleet-alerts. R7, version of
2026-12-19: the step "posts once in #fleet-alerts". `alert_once` refutes it (its third clause: an
entry open at its alert point gets exactly one alert over the run).
-/

namespace Daemon.Faults.AlertTwice

open Daemon Daemon.Witness

def stepAlertTwice (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "point" ∧ e.point = pointAlert then
    match find? e.ref t.entries with
    | some x =>
      if x.alertPoint ≤ e.at_ then
        emit { t with entries := put e.ref { x with alerted := true } t.entries } []
          { kind := "issue_alert", ref := e.ref }
      else (t, [])
    | none => (t, [])
  else stepTable l t e

/-- `task`'s obligation, opened at 1000, its alert point event at 2001000 and the runner's repeat of
it 100 ms later. -/
def twiceRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2001000 task pointAlert,
   pointEvent 2001100 task pointAlert]

theorem alert_twice_breaks_alert_once : ¬ AlertOnce stepAlertTwice := by
  rintro ⟨-, -, h3, -⟩
  obtain ⟨k, -, -, h0⟩ := h3 defaultLimits (alone stepAlertTwice defaultLimits twiceRun) 2
    OutageRow.empty (pointEvent 2001100 task pointAlert)
    { newEntry defaultLimits 1000 121000 (deliver task) with alerted := true } (by decide) rfl rfl
    (by decide) (by decide)
  by_cases hk : k = 1
  · subst hk
    have := h0 2 (by decide)
    revert this
    decide
  · have := h0 1 (fun h => hk h.symm)
    revert this
    decide

/-- Control: on the same run the copy alerts the issue at the first event and not at its repeat,
and this step alerts it at both. -/
theorem alert_twice_control :
    (List.range 3).map (fun i => alertsOf task
        (effectsAt stepTable defaultLimits (alone stepTable defaultLimits twiceRun) i)) =
      [0, 1, 0] ∧
    (List.range 3).map (fun i => alertsOf task
        (effectsAt stepAlertTwice defaultLimits (alone stepAlertTwice defaultLimits twiceRun) i)) =
      [0, 1, 1] := by
  decide

/-- info: 'Daemon.Faults.AlertTwice.alert_twice_breaks_alert_once' depends on axioms: [propext] -/
#guard_msgs in #print axioms alert_twice_breaks_alert_once
/-- info: 'Daemon.Faults.AlertTwice.alert_twice_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms alert_twice_control

end Daemon.Faults.AlertTwice
