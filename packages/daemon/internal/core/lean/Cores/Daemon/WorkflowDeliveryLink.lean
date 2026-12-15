import Cores.Core.Link
import Cores.Daemon.WorkflowLink
import Cores.Daemon.WorkflowDelivery
import Cores.Delivery.Link

namespace Daemon
open Codec

instance : Wire WorkflowDeliveryNotice where
  put x rest := Wire.put x.notice <| Wire.put x.ref rest
  get bs := do
    let (notice, bs) ← Wire.get bs
    let (ref, bs) ← Wire.get bs
    pure (⟨notice, ref⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowDeliveryPublish where
  put x rest := Wire.put x.effect <| Wire.put x.notice rest
  get bs := do
    let (effect, bs) ← Wire.get bs
    let (notice, bs) ← Wire.get bs
    pure (⟨effect, notice⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowDeliveryState where
  put x rest := Wire.put x.workflow <| Wire.put x.delivery <| Wire.put x.notices <| Wire.put x.publishes rest
  get bs := do
    let (workflow, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (notices, bs) ← Wire.get bs
    let (publishes, bs) ← Wire.get bs
    pure (⟨workflow, delivery, notices, publishes⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowDeliveryEvent where
  put x rest := Wire.put x.part <| Wire.put x.workflow <| Wire.put x.delivery rest
  get bs := do
    let (part, bs) ← Wire.get bs
    let (workflow, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    pure (⟨part, workflow, delivery⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowDeliveryRefusal where
  put x rest := Wire.put x.kind <| Wire.put x.ref <| Wire.put x.event rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (ref, bs) ← Wire.get bs
    let (event, bs) ← Wire.get bs
    pure (⟨kind, ref, event⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkflowDeliveryEffect where
  put x rest := Wire.put x.part <| Wire.put x.workflow <| Wire.put x.delivery <| Wire.put x.route rest
  get bs := do
    let (part, bs) ← Wire.get bs
    let (workflow, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (route, bs) ← Wire.get bs
    pure (⟨part, workflow, delivery, route⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

structure WorkflowDeliveryRun where
  limits : Limits
  deliveryLimits : Delivery.Limits
  state : WorkflowDeliveryState
  deriving DecidableEq, Repr, Inhabited

instance : Wire WorkflowDeliveryRun where
  put x rest := Wire.put x.limits <| Wire.put x.deliveryLimits <| Wire.put x.state rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (deliveryLimits, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    pure (⟨limits, deliveryLimits, state⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WorkflowDeliveryNotice where
  mark p x := ⟨Mark.mark (p + 1) x.notice, Mark.mark (p + 2) x.ref⟩
instance : Mark WorkflowDeliveryPublish where
  mark p x := ⟨Mark.mark (p + 1) x.effect, Mark.mark (p + 2) x.notice⟩
instance : Mark WorkflowDeliveryState where
  mark p x := ⟨Mark.mark (p + 1) x.workflow, Mark.mark (p + 2) x.delivery,
    Mark.mark (p + 3) x.notices, Mark.mark (p + 4) x.publishes⟩
instance : Mark WorkflowDeliveryEvent where
  mark p x := ⟨Mark.mark (p + 1) x.part, Mark.mark (p + 2) x.workflow, Mark.mark (p + 3) x.delivery⟩
instance : Mark WorkflowDeliveryRefusal where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.ref, Mark.mark (p + 3) x.event⟩
instance : Mark WorkflowDeliveryEffect where
  mark p x := ⟨Mark.mark (p + 1) x.part, Mark.mark (p + 2) x.workflow,
    Mark.mark (p + 3) x.delivery, Mark.mark (p + 4) x.route⟩
instance : Mark WorkflowDeliveryRun where
  mark p x := ⟨Mark.mark (p + 1) x.limits, Mark.mark (p + 2) x.deliveryLimits, Mark.mark (p + 3) x.state⟩

theorem workflowDeliveryState_get_put (v : WorkflowDeliveryState) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowDeliveryEvent_get_put (v : WorkflowDeliveryEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowDeliveryEffect_get_put (v : WorkflowDeliveryEffect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem workflowDeliveryRun_get_put (v : WorkflowDeliveryRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

/-- info: 'Daemon.workflowDeliveryState_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowDeliveryState_get_put
/-- info: 'Daemon.workflowDeliveryEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowDeliveryEvent_get_put
/-- info: 'Daemon.workflowDeliveryEffect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowDeliveryEffect_get_put
/-- info: 'Daemon.workflowDeliveryRun_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflowDeliveryRun_get_put

namespace WorkflowDeliveryLink
@[export cores_daemon_workflow_delivery_load]
def load (b : ByteArray) : Option WorkflowDeliveryRun := decode b

@[export cores_daemon_workflow_delivery_step]
def step (s : WorkflowDeliveryRun) (b : ByteArray) : Option (WorkflowDeliveryRun × ByteArray) :=
  (decode (α := WorkflowDeliveryEvent) b).map fun e =>
    let (next, effects) := stepWorkflowDelivery s.limits s.deliveryLimits s.state e
    ({ s with state := next }, ⟨(Wire.put next (Wire.put effects [])).toArray⟩)

@[export cores_daemon_workflow_delivery_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked WorkflowDeliveryNotice b
  | 1 => marked WorkflowDeliveryPublish b
  | 2 => marked WorkflowDeliveryState b
  | 3 => marked WorkflowDeliveryEvent b
  | 4 => marked WorkflowDeliveryRefusal b
  | 5 => marked WorkflowDeliveryEffect b
  | 6 => marked WorkflowDeliveryRun b
  | _ => none
end WorkflowDeliveryLink
end Daemon
