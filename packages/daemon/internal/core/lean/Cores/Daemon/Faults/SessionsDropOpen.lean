import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the routing drops the sessions core's Open

The sessions core's `Open` is neither given to the table nor passed out. At the declaration of the
controller's wait the sessions call opens the wait's obligation, but the faulted log gives the table no
Open, so it refutes `routed_sessions_obligations`. The unchanged routing gives the table that Open.
-/

namespace Daemon.Faults.SessionsDropOpen

open Core Runs SessionsRoutes

def rules : Rules := { Rules.exact with fromSessions := fun req l at_ t f =>
  if f.kind = Sessions.EffectOpen then t else Traced.fromSessions req l at_ t f }

def stepF : TracedStep := stepSessionsTracedBy rules

/-- The controller, desired, before it declares its wait. -/
def before : SessionsState := runSessions lim default [desired]

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedObligations stepF := by
  intro h
  have := (h lim before declared).2.1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim before declared).2
    LogReplays stepSessionsTraced lim before declared ∧
      L.filterMap tableObligation = L.flatMap (callObligations lim) ∧
      (L.filterMap tableObligation).map (·.kind) = ["open"] := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDropOpen.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDropOpen.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDropOpen
