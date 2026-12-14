import Cores.Daemon.SessionsWakePasses
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the routing drops the sessions core's wake

The sessions core's `wake` is neither put in the queue nor passed out. At the wait's work point of
`Cores.Daemon.SessionsRuns` the sessions core still closes the wait as `woken`, but the call is not
followed by the request its wake makes, so the log does not replay, which refutes `wake_passes` and
`routed_requests`. The unchanged routing makes and applies the wake's `task_ready` there.
-/

namespace Daemon.Faults.SessionsDropWake

open Core Runs

def rules : Rules := { Rules.exact with fromSessions := fun req l at_ t f =>
  if f.kind = Sessions.EffectWake then t else Traced.fromSessions req l at_ t f }

def stepF : TracedStep := stepSessionsTracedBy rules

set_option maxRecDepth 100000 in
theorem refutes : ¬ WakePassesOf stepF :=
  not_wakePasses (l := lim) (s := waiting) (e := workPoint) (by decide +kernel) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem refutes_routed : ¬ RoutedRequestsOf stepF :=
  not_routed (l := lim) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waiting workPoint).2
    Replays lim waiting workPoint L (stepSessions lim waiting workPoint) ∧
      L[4]? = some (.made (.delivery wakeReady)) ∧
      L[5]? = some (.table (closeEvent 3000 ⟨Sessions.KindWait, "ctl/w1", 1, "woken"⟩)) ∧
      L[7]? = some (.applied (.delivery wakeReady)) := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDropWake.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDropWake.refutes_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_routed
/-- info: 'Daemon.Faults.SessionsDropWake.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDropWake
