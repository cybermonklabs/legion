import Cores.Daemon.Delivery

/-!
A reachable sequence of the routed step under the delivery core's default limits
(`delivery.Defaults()`) and the table's `defaultLimits`, evaluated by `decide`: a worker's task is
ready, so the delivery core opens a deliver obligation and the table its entry; the worker accepts
the prompt and no turn starts; at the entry's work point the delivery core sends the task again in
the same invocation, and the owner check then tells the owner (the project's controller) through a
telling notice; the turn of the controller's session that carried that notice ends the entry. It is
the sequence of `daemon/delivery_test.go`'s fixed cases.
-/

namespace Daemon.DeliveryWitness

open Core

/-- `delivery.Defaults()` -/
def deliveryDefaults : Delivery.Limits :=
  { startBound := 900000, deliverBound := 120000, noticeBound := 900000, turnBound := 120000,
    resultBound := 5000, probeInterval := 30000, publishRetry := 30000, promptFailureLimit := 3,
    promptRetireLimit := 2, providerRetryFirst := 30000, providerRetryMax := 600000, stallBounds := [],
    controllerTurnBound := 5400000 }

def limits : DeliveryLimits := ⟨deliveryDefaults, defaultLimits⟩

def coreEvent (kind : Delivery.EventKind) (at_ : Time) : Delivery.Event :=
  { (default : Delivery.Event) with kind := kind, «at» := at_ }

/-- What the sessions core tells of an agent of launch 1 that is ready and takes tasks and notices;
its owner is the controller. -/
def factsOf (controller : Bool) : Delivery.Facts :=
  { (default : Delivery.Facts) with
    launch := 1, ready := true, sendable := true, recipient := true, controller := controller,
    owner := "ctl", owners := ["ctl"] }

def owedTask : ID := ⟨Delivery.KindDeliver, "worker-a/T1", 1⟩
def ownerTelling : String := "tell:owner:deliver:worker-a/T1:1"

/-! The task is ready at 2000, so its entry's work point is at 122000. The delivery core's effects
that the later events name are its render (effect 4), its prompt (effect 6) and the publish of the
owner's telling notice (effect 9). -/

def toldAndCarried : List DeliveryEvent :=
  [deliveryCoreEvent { coreEvent Delivery.EventUp 1000 with up := ⟨"worker-a", 1, ""⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventFacts 1000 with facts := ⟨"worker-a", factsOf false⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventUp 1000 with up := ⟨"ctl", 1, ""⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventFacts 1000 with facts := ⟨"ctl", factsOf true⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventTaskReady 2000 with
     taskReady := { (default : Delivery.TaskReady) with
       task := "T1", agent := "worker-a", run := "R1", role := "implementer" } },
   deliveryCoreEvent { coreEvent Delivery.EventRendered 3000 with rendered := ⟨4, false, "d"⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventPromptAnswer 4000 with
     promptAnswer := ⟨6, ⟨1, 1⟩, Delivery.AnswerAccepted⟩ },
   deliveryPointEvent 122000 owedTask pointWork,
   deliveryCoreEvent { coreEvent Delivery.EventPublished 123000 with
     published := ⟨9, Delivery.PublishAccepted⟩ },
   deliveryCoreEvent { coreEvent Delivery.EventNoticeShown 123500 with
     noticeShown := ⟨"ctl", 1, ownerTelling, 1⟩ }]

/-- The routed state before event `k` of `evs`, from the empty state. -/
def stateAt (evs : List DeliveryEvent) (k : Nat) : DeliveryState :=
  runDelivery limits default (evs.take k)

/-- The effects of event `i` of `evs`. -/
def effectsAt (evs : List DeliveryEvent) (i : Nat) : List DeliveryEffect :=
  match evs[i]? with
  | some e => (stepDelivery limits (stateAt evs i) e).2
  | none => []

set_option maxRecDepth 100000 in
/-- Two agents only: the kernel's evaluation of `Delivery.step` grows past use with a third. -/
theorem toldAndCarried_ends_the_entry :
    -- The ready opens the deliver obligation's entry, its work point 120000 after it.
    (stateAt toldAndCarried 5).table.entries.map (fun e => (e.id, e.workPoint)) =
      [(owedTask, 122000)] ∧
    -- Before the work point the task is accepted and has not started.
    (stateAt toldAndCarried 7).delivery.tasks.map (fun u => (u.id, u.phase, u.started)) =
      [("T1", Delivery.TaskAccepted, false)] ∧
    -- At the work point the delivery core sends the task again, its second send of invocation 1,
    -- and then the owner's telling notice goes to the controller; neither the table's work point
    -- nor its owner notice passes out.
    (effectsAt toldAndCarried 7).map (fun f => (f.core, f.delivery.kind)) =
      [("delivery", Delivery.EffectPrompt), ("delivery", Delivery.EffectPublish)] ∧
    (effectsAt toldAndCarried 7).head?.map
        (fun f => (f.delivery.prompt.task, f.delivery.prompt.invocation, f.delivery.prompt.send)) =
      some ("T1", 1, 2) ∧
    (effectsAt toldAndCarried 7).getLast?.map (fun f =>
        (f.delivery.publish.notice, f.delivery.publish.recipient, f.delivery.publish.telling,
          f.delivery.publish.cause)) =
      some (ownerTelling, "ctl", true, "owner") ∧
    (stateAt toldAndCarried 8).tellings = [⟨ownerTelling, owedTask⟩] ∧
    (find? owedTask (stateAt toldAndCarried 8).table.entries).map (fun e => (e.workDue, e.ownerTold)) =
      some (true, true) ∧
    -- The turn that carried the telling notice ends the entry and the telling; the episode stays
    -- the highest of its kind and subject, so it never opens again.
    (stateAt toldAndCarried 10).table.entries = [] ∧
    (stateAt toldAndCarried 10).tellings = [] ∧
    (stateAt toldAndCarried 10).table.highest = [⟨Delivery.KindDeliver, "worker-a/T1", 1⟩] := by
  decide +kernel

/-- info: 'Daemon.DeliveryWitness.toldAndCarried_ends_the_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms toldAndCarried_ends_the_entry

end Daemon.DeliveryWitness
