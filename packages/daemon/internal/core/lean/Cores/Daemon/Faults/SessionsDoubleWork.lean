import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a delivery `work` request is queued twice

The routing puts each `work` request of the delivery core's place in the queue twice. At the wait's
work point of `Cores.Daemon.SessionsRuns` the delivery call on the wake's `task_ready` (entry 8) tells
the agent's work once and is followed by two such requests, which refutes `routed_requests`; the
unchanged routing queues it once.
-/

namespace Daemon.Faults.SessionsDoubleWork

open Core Runs

def fromDelivery (req : Req) (at_ : Time) (t : Traced) (x : DeliveryEffect) : Traced :=
  match placeRequest at_ x with
  | some e => if e.kind = Sessions.EventWork then req (req t (.sessions e)) (.sessions e) else req t (.sessions e)
  | none => t.pass ⟨x.core, {}, x.delivery, x.table, 0⟩

def stepF : TracedStep := stepSessionsTracedBy { Rules.exact with fromDelivery }

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := lim) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep lim waiting workPoint (stepSessionsTraced lim waiting workPoint).1
      (stepSessionsTraced lim waiting workPoint).2 ∧
    (stepSessionsTraced lim waiting workPoint).2[8]? =
      some (.delivery (deliveryBefore (stepSessionsTraced lim waiting workPoint).2 8) (deliveryCoreEvent wakeReady)) := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDoubleWork.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDoubleWork.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDoubleWork
