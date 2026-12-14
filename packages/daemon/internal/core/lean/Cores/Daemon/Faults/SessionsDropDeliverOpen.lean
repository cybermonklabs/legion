import Cores.Daemon.SessionsWakePasses
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the place gives the wake call's deliver Open no table step

The faulted step's place takes no deliver Open into its table: its table ends the step without the
deliver entries the step opened. Its log is the unchanged one. At the wait's work point of
`Cores.Daemon.SessionsRuns` the wake's task's obligation `(deliver, ctl/wait:ctl/w1:1, 1)` is then
owed with no entry in the table, so the log does not replay to the step, which refutes `wake_passes`;
and every premise of `wake_record_final` holds on its log (the log is the unchanged one, whose replay
keeps the record) while its final table lacks the entry, which refutes `wake_record_final`. The
unchanged step holds that entry.
-/

namespace Daemon.Faults.SessionsDropDeliverOpen

open Core Runs

/-- The table without the deliver entries `t0` did not hold. -/
def dropOpened (t0 t : Table) : Table :=
  { t with entries := t.entries.filter fun x => x.id.kind != Delivery.KindDeliver || t0.entries.contains x }

def stepF : TracedStep := fun l s e =>
  let r := stepSessionsTraced l s e
  (({ r.1.1 with delivery := { r.1.1.delivery with table := dropOpened s.delivery.table r.1.1.delivery.table } },
    r.1.2), r.2)

set_option maxRecDepth 100000 in
theorem refutes : ¬ WakePassesOf stepF :=
  not_wakePasses (l := lim) (s := waiting) (e := workPoint) (by decide +kernel) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem refutes_final : ¬ RecordFinalOf stepF := by
  intro h
  have hp : (stepF lim waiting workPoint).1 ≠ (waiting, [overflowEffect lim waiting]) ∧
      (stepF lim waiting workPoint).2[7]? = some (.applied (.delivery wakeReady)) ∧
      (stepF lim waiting workPoint).2[8]? =
        some (.delivery (deliveryBefore (stepF lim waiting workPoint).2 8) (deliveryCoreEvent wakeReady)) ∧
      wakeReady.kind = Delivery.EventTaskReady ∧ wakeReady.taskReady.entry = 0 ∧
      wakeReady.taskReady.newsOnly = false ∧ wakeReady.taskReady.resend = false ∧
      Wake.ReadyForTask (deliveryBefore (stepF lim waiting workPoint).2 8).delivery wakeReady.taskReady.agent
        wakeReady.taskReady.task ∧
      (∀ o ∈ (deliveryBefore (stepF lim waiting workPoint).2 8).delivery.owed, o.kind = Delivery.KindDeliver →
        Wake.InTable (deliveryBefore (stepF lim waiting workPoint).2 8).table ⟨o.kind, o.subject, o.episode⟩) ∧
      above (deliveryBefore (stepF lim waiting workPoint).2 8).table.highest
        ⟨Delivery.KindDeliver, Delivery.deliverSubject wakeReady.taskReady.agent wakeReady.taskReady.task,
          (deliveryBefore (stepF lim waiting workPoint).2 8).delivery.lastEpisode + 1⟩ = true ∧
      KeepsRecord lim waiting workPoint (stepF lim waiting workPoint).2 (7 + 2)
        (Delivery.deliverSubject wakeReady.taskReady.agent wakeReady.taskReady.task) ∧
      ¬ ∃ o ∈ (stepF lim waiting workPoint).1.1.delivery.delivery.owed, o.kind = Delivery.KindDeliver ∧
        o.carrier = Delivery.deliverSubject wakeReady.taskReady.agent wakeReady.taskReady.task ∧
        Wake.InTable (stepF lim waiting workPoint).1.1.delivery.table ⟨o.kind, o.subject, o.episode⟩ := by
    unfold Wake.ReadyForTask Wake.InTable
    decide +kernel
  have h' := h lim waiting workPoint
  generalize stepF lim waiting workPoint = R at hp h'
  generalize deliveryBefore R.2 8 = d at hp
  obtain ⟨h1, h2, h3, hk, he, hn, hr, h4, h5, h6, h7, h8⟩ := hp
  exact h8 (h' h1 7 d wakeReady h2 h3 hk he hn hr h4 h5 h6 h7)

set_option maxRecDepth 100000 in
theorem valid :
    Wake.InTable (stepSessions lim waiting workPoint).1.delivery.table
      ⟨Delivery.KindDeliver, "ctl/wait:ctl/w1:1", 1⟩ ∧
    ¬ Wake.InTable (stepF lim waiting workPoint).1.1.delivery.table ⟨Delivery.KindDeliver, "ctl/wait:ctl/w1:1", 1⟩ := by
  unfold Wake.InTable
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDropDeliverOpen.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDropDeliverOpen.refutes_final' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_final
/-- info: 'Daemon.Faults.SessionsDropDeliverOpen.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDropDeliverOpen
