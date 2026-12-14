import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the owner checks run while requests wait

The step runs the owner checks its event owes before it drains the queue. At the wait's work point of
`Cores.Daemon.SessionsRuns` the wait's owner check runs while its work point still waits in the queue,
before the sessions core acted on it, so it refutes `routed_work_points`. The unchanged routing runs
the check once the queue is empty.
-/

namespace Daemon.Faults.OwnerCheckBeforeDrain

open Core Runs SessionsRoutes

def stepF : TracedStep := fun l s e =>
  let (t, checks) := Traced.start Rules.exact l s e
  match Traced.checksThen Rules.exact l checks t (l.fuel s) with
  | (t, none) => ((s, [overflowEffect l s]), t.log)
  | (t, some f) => match Traced.drain Rules.exact l f t with
    | (t, none) => ((s, [overflowEffect l s]), t.log)
    | (t, some _) => ((t.c.s, t.c.out), t.log)

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedWorkPoints stepF := by
  intro h
  have hrun : (stepF lim waiting workPoint).1.2 ≠ [overflowEffect lim waiting] ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧
        (stepF lim waiting workPoint).2.count (.check workPoint.point.at_ g.ref 0) = 0 := by
    decide +kernel
  obtain ⟨hnr, g, hg, hk, hw, h0⟩ := hrun
  have := (((h lim waiting workPoint).2 hnr rfl).1 rfl g hg hk).1 hw
  omega

set_option maxRecDepth 100000 in
theorem valid :
    let L := (stepSessionsTraced lim waiting workPoint).2
    LogReplays stepSessionsTraced lim waiting workPoint ∧
      ∃ g ∈ (stepTable lim.delivery.table waiting.delivery.table workPoint.point).2, g.kind = "work_point" ∧
        g.ref.kind = Sessions.KindWait ∧ L.count (.check workPoint.point.at_ g.ref 0) = 1 := by
  decide +kernel

/-- info: 'Daemon.Faults.OwnerCheckBeforeDrain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.OwnerCheckBeforeDrain.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.OwnerCheckBeforeDrain
