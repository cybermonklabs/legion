import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a declared wait's work point goes to the delivery core

The routing sends the work point of a `wait` obligation to the delivery core's place, as it sends a
`deliver` or `notice` obligation's. At the wait's work point of `Cores.Daemon.SessionsRuns` the
sessions core never gets the work point, so it refutes `routed_work_points`. The unchanged routing
applies it to the sessions core once, and then runs its owner check.
-/

namespace Daemon.Faults.WaitPointToDelivery

open Core Runs SessionsRoutes

def atPointF (req : Req) (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    Traced × List (Time × ID) :=
  if g.kind = "work_point" ∧ g.ref.kind = Sessions.KindWait then
    (req tc.1 (.delivery (deliveryWorkPoint at_ g.ref)), tc.2 ++ [(at_, g.ref)])
  else Traced.atPoint req at_ tc g

def rules : Rules := { Rules.exact with atPoint := atPointF }

def stepF : TracedStep := stepSessionsTracedBy rules

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedWorkPoints stepF := by
  intro h
  have hrun : (stepF lim waiting workPoint).1.2 ≠ [overflowEffect lim waiting] ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧
        (stepF lim waiting workPoint).2.count (.applied (.sessions (sessionsWorkPoint workPoint.point.at_ g.ref))) = 0 := by
    decide +kernel
  obtain ⟨hnr, g, hg, hk, hw, h0⟩ := hrun
  have := (((h lim waiting workPoint).2 hnr rfl).1 rfl g hg hk).1 hw
  omega

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waiting workPoint).2
    LogReplays stepSessionsTraced lim waiting workPoint ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧
        L.count (.applied (.sessions (sessionsWorkPoint workPoint.point.at_ g.ref))) = 1 ∧
        L.count (.check workPoint.point.at_ g.ref 0) = 1 ∧
        L.idxOf (.applied (.sessions (sessionsWorkPoint workPoint.point.at_ g.ref))) <
          L.idxOf (.check workPoint.point.at_ g.ref 0) := by
  decide +kernel

/-- info: 'Daemon.Faults.WaitPointToDelivery.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.WaitPointToDelivery.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.WaitPointToDelivery
