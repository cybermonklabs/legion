import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a declared wait's work point goes to the sessions core twice

The routing puts the work point of a `wait` obligation in the queue twice. At the wait's work point
of `Cores.Daemon.SessionsRuns` the sessions core gets it twice, so it refutes `routed_work_points`.
The unchanged routing applies it once.
-/

namespace Daemon.Faults.DoubleWaitPoint

open Core Runs SessionsRoutes

def atPointF (req : Req) (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    Traced × List (Time × ID) :=
  if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    let r : Request := .sessions (sessionsWorkPoint at_ g.ref)
    (req (req tc.1 r) r, tc.2 ++ [(at_, g.ref)])
  else Traced.atPoint req at_ tc g

def rules : Rules := { Rules.exact with atPoint := atPointF }

def stepF : TracedStep := stepSessionsTracedBy rules

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedWorkPoints stepF := by
  intro h
  have hrun : (stepF lim waiting workPoint).1.2 ≠ [overflowEffect lim waiting] ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧
        (stepF lim waiting workPoint).2.count (.applied (.sessions (sessionsWorkPoint workPoint.point.at_ g.ref))) = 2 := by
    decide +kernel
  obtain ⟨hnr, g, hg, hk, hw, h2⟩ := hrun
  have := (((h lim waiting workPoint).2 hnr rfl).1 rfl g hg hk).1 hw
  omega

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waiting workPoint).2
    LogReplays stepSessionsTraced lim waiting workPoint ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧
        L.count (.applied (.sessions (sessionsWorkPoint workPoint.point.at_ g.ref))) = 1 := by
  decide +kernel

/-- info: 'Daemon.Faults.DoubleWaitPoint.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.DoubleWaitPoint.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.DoubleWaitPoint
