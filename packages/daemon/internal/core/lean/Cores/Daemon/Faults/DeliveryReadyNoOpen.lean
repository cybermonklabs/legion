import Cores.Daemon.SessionsWake
import Cores.Daemon.DeliveryWitnesses

/-!
# Planted fault: the delivery core takes a ready agent's `task_ready` and opens nothing

A delivery step that drops its deliver Opens. A worker is up and told ready and unblocked, and holds
no task and no obligation; its `task_ready` of `T1` meets every condition of `ReadyForTask`, and the
faulted step neither opens the task's deliver obligation nor carries one the core owed, which
refutes `ready_records`. The unchanged step owes `(deliver, worker-a/T1, 1)`, carried by the task,
and emits its Open.
-/

namespace Daemon.Faults.DeliveryReadyNoOpen

open Core Wake DeliveryWitness

/-- `ready_records`, stated for a step function of the delivery core. -/
def ReadyRecordsOf (f : Delivery.StepFn) : Prop :=
  ∀ l d te, te.kind = Delivery.EventTaskReady → te.taskReady.entry = 0 → te.taskReady.newsOnly = false →
    te.taskReady.resend = false → ReadyForTask d te.taskReady.agent te.taskReady.task →
    CarriesRecord d (f l d te).1 (f l d te).2 te.taskReady.agent te.taskReady.task

theorem holds : ReadyRecordsOf Delivery.step := ready_records

def stepF : Delivery.StepFn := fun l s e =>
  let r := Delivery.step l s e
  (r.1, r.2.filter fun x => !(x.kind == Delivery.EffectOpen && x.«open».kind == Delivery.KindDeliver))

/-- A worker up on launch 1 and told ready, sendable and unblocked. -/
def ready : Delivery.State :=
  Delivery.run deliveryDefaults default
    [{ coreEvent Delivery.EventUp 1000 with up := ⟨"worker-a", 1, ""⟩ },
     { coreEvent Delivery.EventFacts 1000 with facts := ⟨"worker-a", factsOf false⟩ }]

def taskT1 : Delivery.Event :=
  { coreEvent Delivery.EventTaskReady 2000 with
    taskReady := { (default : Delivery.TaskReady) with task := "T1", agent := "worker-a", run := "R1" } }

theorem readyFor : ReadyForTask ready "worker-a" "T1" := by
  unfold ReadyForTask; decide +kernel

set_option maxRecDepth 100000 in
theorem refutes : ¬ ReadyRecordsOf stepF := by
  intro h
  have := h deliveryDefaults ready taskT1 rfl rfl rfl rfl readyFor
  revert this
  unfold CarriesRecord
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    (⟨Delivery.KindDeliver, "worker-a/T1", 1, "worker-a/T1"⟩ : Delivery.Owed) ∈
      (Delivery.step deliveryDefaults ready taskT1).1.owed ∧
    (Delivery.step deliveryDefaults ready taskT1).2.any (fun x => x.kind == Delivery.EffectOpen &&
      x.«open».kind == Delivery.KindDeliver && x.«open».subject == "worker-a/T1" && x.«open».episode == 1) = true := by
  decide +kernel

/-- info: 'Daemon.Faults.DeliveryReadyNoOpen.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.DeliveryReadyNoOpen.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.DeliveryReadyNoOpen
