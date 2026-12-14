import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the routing gives the table a sessions Open without logging it

The table takes the Open, but the log does not show it. At the declaration of the controller's wait
the faulted log does not replay: the sessions call owes the Open's table event next, and the log
holds none, so it refutes `routed_sessions_obligations` by its `Replays` clause. The unchanged
routing's log replays to the step there.
-/

namespace Daemon.Faults.SessionsHiddenTableStep

open Core Runs SessionsRoutes

def fromSessionsF (req : Req) (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) : Traced :=
  if f.kind = Sessions.EffectOpen then { c := (t.table l (openEvent at_ f.«open»)).c, log := t.log }
  else Traced.fromSessions req l at_ t f

def rules : Rules := { Rules.exact with fromSessions := fromSessionsF }

def stepF : TracedStep := stepSessionsTracedBy rules

/-- The controller, desired, before it declares its wait. -/
def before : SessionsState := runSessions lim default [desired]

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedObligations stepF := by
  intro h
  have := (h lim before declared).1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    LogReplays stepSessionsTraced lim before declared ∧
      ((stepSessionsTraced lim before declared).2.filterMap tableObligation).map (·.kind) = ["open"] := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsHiddenTableStep.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsHiddenTableStep.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsHiddenTableStep
