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

namespace WorkflowDeliveryLink
@[export cores_daemon_workflow_delivery_load]
def load (b : ByteArray) : Option WorkflowDeliveryRun := decode b

@[export cores_daemon_workflow_delivery_step]
def step (s : WorkflowDeliveryRun) (b : ByteArray) : Option (WorkflowDeliveryRun × ByteArray) :=
  (decode (α := WorkflowDeliveryEvent) b).map fun e =>
    let (next, effects) := stepWorkflowDelivery s.limits s.deliveryLimits s.state e
    ({ s with state := next }, ⟨(Wire.put next (Wire.put effects [])).toArray⟩)
end WorkflowDeliveryLink
end Daemon
