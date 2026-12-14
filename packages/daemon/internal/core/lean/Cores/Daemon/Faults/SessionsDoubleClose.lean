import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the routing gives the table each sessions Close twice

At the wait's work point of `Cores.Daemon.SessionsRuns` the sessions core closes the wait as `woken`
once, but the faulted log gives the table that Close twice, so it refutes
`routed_sessions_obligations`. The unchanged routing gives it once.
-/

namespace Daemon.Faults.SessionsDoubleClose

open Core Runs SessionsRoutes

def fromSessionsF (req : Req) (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) : Traced :=
  if f.kind = Sessions.EffectClose then (t.table l (closeEvent at_ f.close)).table l (closeEvent at_ f.close)
  else Traced.fromSessions req l at_ t f

def rules : Rules := { Rules.exact with fromSessions := fromSessionsF }

def stepF : TracedStep := stepSessionsTracedBy rules

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedObligations stepF := by
  intro h
  have := (h lim waiting workPoint).2.1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waiting workPoint).2
    LogReplays stepSessionsTraced lim waiting workPoint ∧
      L.filterMap tableObligation = L.flatMap (callObligations lim) ∧
      (L.filterMap tableObligation).map (·.kind) = ["close"] := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDoubleClose.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDoubleClose.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDoubleClose
