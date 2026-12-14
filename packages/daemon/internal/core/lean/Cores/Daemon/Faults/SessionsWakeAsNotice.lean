import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a wake is given to the delivery core as a notice

The routing queues the sessions core's `wake` as a `notice_ready` of the wake's task to its agent in
place of the `task_ready`. At the wait's work point of `Cores.Daemon.SessionsRuns` the sessions call
(entry 3) is followed by a request its effects do not make, so the log neither replays nor meets
`CallsMake`, which refutes `routed_requests`; the unchanged routing queues the `task_ready` there.
-/

namespace Daemon.Faults.SessionsWakeAsNotice

open Core Runs

/-- The notice the faulted routing makes of a wake. -/
def wakeNotice (at_ : Time) (f : Sessions.Effect) : Delivery.Event :=
  { DeliveryWitness.coreEvent Delivery.EventNoticeReady at_ with
    noticeReady := ⟨f.wake.task, f.wake.agent, "", "wake", false⟩ }

def fromSessions (req : Req) (l : SessionsLimits) (at_ : Time) (t : Traced) (f : Sessions.Effect) : Traced :=
  if f.kind = Sessions.EffectWake then req t (.delivery (wakeNotice at_ f))
  else Traced.fromSessions req l at_ t f

def stepF : TracedStep := stepSessionsTracedBy { Rules.exact with fromSessions }

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := lim) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep lim waiting workPoint (stepSessionsTraced lim waiting workPoint).1
      (stepSessionsTraced lim waiting workPoint).2 ∧
    (stepSessionsTraced lim waiting workPoint).2[4]? = some (.made (.delivery wakeReady)) := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsWakeAsNotice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsWakeAsNotice.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsWakeAsNotice
