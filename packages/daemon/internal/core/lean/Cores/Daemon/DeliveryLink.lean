import Cores.Daemon.DeliveryWire

/-!
# `Daemon.DeliveryLink`: the exports Go's `internal/core/daemon/leancopy` links for the routed step

`load` decodes the limits of both cores and a routed state, `step` applies one encoded
`DeliveryEvent` with `stepDelivery` and answers the next state followed by the effects, and
`roundtrip` decodes, marks and encodes one value of the routed step's types.
-/

namespace Daemon.DeliveryLink

open Codec

@[export cores_daemon_delivery_load]
def load (b : ByteArray) : Option DeliveryRun := decode b

@[export cores_daemon_delivery_step]
def step (s : DeliveryRun) (b : ByteArray) : Option (DeliveryRun × ByteArray) :=
  (decode (α := DeliveryEvent) b).map fun e =>
    let r := stepDelivery s.limits s.state e
    ({ s with state := r.1 }, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

/-- The type numbers of the round trip, in the order `delivery.go` declares the types. -/
@[export cores_daemon_delivery_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked DeliveryLimits b
  | 1 => marked Telling b
  | 2 => marked DeliveryState b
  | 3 => marked DeliveryEvent b
  | 4 => marked DeliveryEffect b
  | _ => none

end Daemon.DeliveryLink
