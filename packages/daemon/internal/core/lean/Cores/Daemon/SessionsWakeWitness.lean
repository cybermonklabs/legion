import Cores.Daemon.SessionsWakePasses
import Cores.Daemon.SessionsRuns

/-!
# `wakePasses_reached`: `wake_passes`' premises met on a real run

At the work point of the run of `Cores.Daemon.SessionsRuns`, evaluated by `decide +kernel`: the step is
not refused and its log replays to it; the log closes episode 1 of the wait `ctl/w1` as `woken`
(entry 5) right after making its wake's `task_ready` of task `wait:ctl/w1:1` (entry 4), applies that
request (entry 7, the first applied as it was the first made) and calls the delivery core on it
(entry 8). There the delivery core is ready for the task, the place's table holds the entry of every
deliver obligation the core owes and has opened none of the task's subject, and after the call the
core owes the obligation `(deliver, ctl/wait:ctl/w1:1, 1)` carried by the task, whose entry, under
that full identity, the place's table holds after the call and at the end of the step.
-/

namespace Daemon.SessionsWakeWitness

open Core Runs

/-- The point step's log. -/
def pointLog : List Call := (stepSessionsTraced lim waiting workPoint).2

/-- The delivery core's place before the wake's `task_ready` call. -/
def callState : DeliveryState := deliveryBefore pointLog 8

/-- The obligation the wake's task carries. -/
def record : Delivery.Owed := ⟨Delivery.KindDeliver, "ctl/wait:ctl/w1:1", 1, "ctl/wait:ctl/w1:1"⟩

set_option maxRecDepth 100000 in
theorem wakePasses_reached :
    stepSessions lim waiting workPoint ≠ (waiting, [overflowEffect lim waiting]) ∧
    Replays lim waiting workPoint pointLog (stepSessions lim waiting workPoint) ∧
    pointLog[4]? = some (.made (.delivery wakeReady)) ∧
    pointLog[5]? = some (.table (closeEvent 3000 ⟨Sessions.KindWait, "ctl/w1", 1, "woken"⟩)) ∧
    WakeTask wakeReady "ctl/w1" 1 ∧
    pointLog[7]? = some (.applied (.delivery wakeReady)) ∧
    (appliedOf (pointLog.take 7)).length = (madeOf (pointLog.take 4)).length ∧
    pointLog[8]? = some (.delivery callState (deliveryCoreEvent wakeReady)) ∧
    Wake.ReadyForTask callState.delivery "ctl" "wait:ctl/w1:1" ∧
    (∀ o ∈ callState.delivery.owed, o.kind = Delivery.KindDeliver →
      Wake.InTable callState.table ⟨o.kind, o.subject, o.episode⟩) ∧
    above callState.table.highest ⟨Delivery.KindDeliver, "ctl/wait:ctl/w1:1", callState.delivery.lastEpisode + 1⟩ =
      true ∧
    record ∈ (stepDelivery lim.delivery callState (deliveryCoreEvent wakeReady)).1.delivery.owed ∧
    record.carrier = Delivery.deliverSubject "ctl" "wait:ctl/w1:1" ∧
    Wake.InTable (stepDelivery lim.delivery callState (deliveryCoreEvent wakeReady)).1.table
      ⟨record.kind, record.subject, record.episode⟩ ∧
    Wake.InTable (stepSessions lim waiting workPoint).1.delivery.table ⟨record.kind, record.subject, record.episode⟩ := by
  unfold WakeTask Wake.ReadyForTask Wake.InTable
  decide +kernel

/-- info: 'Daemon.SessionsWakeWitness.wakePasses_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wakePasses_reached

set_option maxRecDepth 100000 in
/-- `recordFinal_reached`: `wake_record_final`'s preservation premise met on the same run: every
replay step after the wake's delivery call keeps the task's record, and the final state owes the
obligation `(deliver, ctl/wait:ctl/w1:1, 1)` the task carries and its final table holds its entry. -/
theorem recordFinal_reached :
    KeepsRecord lim waiting workPoint pointLog 9 (Delivery.deliverSubject "ctl" "wait:ctl/w1:1") ∧
    record ∈ (stepSessions lim waiting workPoint).1.delivery.delivery.owed ∧
    record.carrier = Delivery.deliverSubject "ctl" "wait:ctl/w1:1" ∧
    Wake.InTable (stepSessions lim waiting workPoint).1.delivery.table ⟨record.kind, record.subject, record.episode⟩ := by
  unfold Wake.InTable
  decide +kernel

/-- info: 'Daemon.SessionsWakeWitness.recordFinal_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms recordFinal_reached

end Daemon.SessionsWakeWitness
