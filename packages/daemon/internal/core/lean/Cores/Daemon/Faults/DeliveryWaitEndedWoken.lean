import Cores.Daemon.SessionsWake
import Cores.Daemon.DeliveryWitnesses

/-!
# Planted fault: the delivery core ends a wait with cause `woken`

A delivery step that names the cause `woken` on each `wait_ended` it emits. A worker is up and told
ready, unblocked and waiting; its `task_ready` of `T1` ends its wait, and the faulted step's
`wait_ended` names `woken`, which refutes `task_cause`. The unchanged step names `task`.
-/

namespace Daemon.Faults.DeliveryWaitEndedWoken

open Core Wake DeliveryWitness

/-- `task_cause`, stated for a step function of the delivery core. -/
def TaskCauseOf (f : Delivery.StepFn) : Prop :=
  ∀ l s e, ∀ x ∈ (f l s e).2, TaskCause x

theorem holds : TaskCauseOf Delivery.step := task_cause

def woken (x : Delivery.Effect) : Delivery.Effect :=
  if x.kind = Delivery.EffectWaitEnded then { x with waitEnded := { x.waitEnded with cause := "woken" } } else x

def stepF : Delivery.StepFn := fun l s e =>
  let r := Delivery.step l s e
  (r.1, r.2.map woken)

/-- A worker up on launch 1 and told ready, sendable, unblocked and waiting. -/
def waitingWorker : Delivery.State :=
  Delivery.run deliveryDefaults default
    [{ coreEvent Delivery.EventUp 1000 with up := ⟨"worker-a", 1, ""⟩ },
     { coreEvent Delivery.EventFacts 1000 with facts := ⟨"worker-a", { factsOf false with waiting := true }⟩ }]

def taskT1 : Delivery.Event :=
  { coreEvent Delivery.EventTaskReady 2000 with
    taskReady := { (default : Delivery.TaskReady) with task := "T1", agent := "worker-a", run := "R1" } }

set_option maxRecDepth 100000 in
theorem refutes : ¬ TaskCauseOf stepF := by
  intro h
  have hx : ∃ x ∈ (stepF deliveryDefaults waitingWorker taskT1).2,
      x.kind = Delivery.EffectWaitEnded ∧ x.waitEnded.cause = "woken" := by
    decide +kernel
  obtain ⟨x, hx, hk, hc⟩ := hx
  have := h _ _ _ x hx hk
  rw [hc] at this
  exact absurd this (by decide)

set_option maxRecDepth 100000 in
theorem valid :
    (Delivery.step deliveryDefaults waitingWorker taskT1).2.any (fun x =>
      x.kind == Delivery.EffectWaitEnded && x.waitEnded.cause == "task") = true := by
  decide +kernel

/-- info: 'Daemon.Faults.DeliveryWaitEndedWoken.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.DeliveryWaitEndedWoken.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.DeliveryWaitEndedWoken
