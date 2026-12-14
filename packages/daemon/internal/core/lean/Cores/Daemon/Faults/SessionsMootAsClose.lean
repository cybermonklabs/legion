import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the routing gives the table a sessions Moot as a Close

A Moot reaches the table as a Close whose outcome is the Moot's withdrawal, so the table ends the
entry as if the work were done. An agent of issue `I` declares a wait, which opens its obligation;
at the project's pause the sessions core moots it by `project_pause`, and the faulted log gives the
table a Close instead, so it refutes `routed_sessions_obligations`. The unchanged routing gives the
table the Moot.
-/

namespace Daemon.Faults.SessionsMootAsClose

open Core Runs SessionsRoutes

def fromSessionsF (req : Req) (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) : Traced :=
  if f.kind = Sessions.EffectMoot then
    t.table l (closeEvent at_ ⟨f.moot.kind, f.moot.subject, f.moot.episode, f.moot.by_⟩)
  else Traced.fromSessions req l at_ t f

def rules : Rules := { Rules.exact with fromSessions := fromSessionsF }

def stepF : TracedStep := stepSessionsTracedBy rules

/-- Agent `w` of issue `I`, desired. -/
def desiredW : SessionsEvent := sessionsCoreEvent
  { kind := Sessions.EventDesired, «at» := 1000,
    desired := { agent := "w", issue := "I", wants := [{ reason := Sessions.ReasonStep, ref := "T1" }] } }

/-- `w`'s wait of 15 minutes. -/
def declaredW : SessionsEvent := sessionsCoreEvent
  { kind := Sessions.EventWaitDeclared, «at» := 2000,
    waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }

/-- The state with `w`'s wait declared. -/
def waitingW : SessionsState := runSessions lim default [desiredW, declaredW]

/-- The project's pause. -/
def pause : SessionsEvent := sessionsCoreEvent { kind := Sessions.EventPauseSet, «at» := 3000, paused := true }

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedObligations stepF := by
  intro h
  have := (h lim waitingW pause).2.1
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waitingW pause).2
    LogReplays stepSessionsTraced lim waitingW pause ∧
      L.filterMap tableObligation = L.flatMap (callObligations lim) ∧
      (L.filterMap tableObligation).map (·.kind) = ["moot"] := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsMootAsClose.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsMootAsClose.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsMootAsClose
