import Cores.Daemon.Delivery
import Cores.Daemon.TableWire
import Cores.Delivery.Codec

/-!
The byte encoding of the routed step's types (`Codec.Wire`), field by field in the order the Go
structs of `internal/core/daemon/delivery.go` declare them, and the marks of their round trip
(`Codec.Mark`), as Go's `internal/core/daemon/leancopy` writes, reads and marks them. A field of the
delivery core's types uses `Cores/Delivery/Codec.lean`'s instance, and one of the table's
`TableWire.lean`'s.
-/

namespace Daemon

open Codec

instance : Wire DeliveryLimits where
  put x rest := Wire.put x.delivery <| Wire.put x.table rest
  get bs := do
    let (delivery, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    pure (⟨delivery, table⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Telling where
  put x rest := Wire.put x.notice <| Wire.put x.ref rest
  get bs := do
    let (notice, bs) ← Wire.get bs
    let (ref, bs) ← Wire.get bs
    pure (⟨notice, ref⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire DeliveryState where
  put x rest := Wire.put x.delivery <| Wire.put x.table <| Wire.put x.tellings rest
  get bs := do
    let (delivery, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    let (tellings, bs) ← Wire.get bs
    pure (⟨delivery, table, tellings⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire DeliveryEvent where
  put x rest := Wire.put x.kind <| Wire.put x.delivery <| Wire.put x.point rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (point, bs) ← Wire.get bs
    pure (⟨kind, delivery, point⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire DeliveryEffect where
  put x rest := Wire.put x.core <| Wire.put x.delivery <| Wire.put x.table rest
  get bs := do
    let (core, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    pure (⟨core, delivery, table⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark DeliveryLimits where
  mark p x := ⟨Mark.mark (p + 1) x.delivery, Mark.mark (p + 2) x.table⟩

instance : Mark Telling where
  mark p x := ⟨Mark.mark (p + 1) x.notice, Mark.mark (p + 2) x.ref⟩

instance : Mark DeliveryState where
  mark p x := ⟨Mark.mark (p + 1) x.delivery, Mark.mark (p + 2) x.table, Mark.mark (p + 3) x.tellings⟩

instance : Mark DeliveryEvent where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.delivery, Mark.mark (p + 3) x.point⟩

instance : Mark DeliveryEffect where
  mark p x := ⟨Mark.mark (p + 1) x.core, Mark.mark (p + 2) x.delivery, Mark.mark (p + 3) x.table⟩

/-- What the routed step's link holds between events: the limits of both cores and the state. -/
structure DeliveryRun where
  limits : DeliveryLimits
  state : DeliveryState
deriving DecidableEq, Repr, Inhabited

instance : Wire DeliveryRun where
  put x rest := Wire.put x.limits <| Wire.put x.state rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    pure (⟨limits, state⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

theorem deliveryLimits_get_put (v : DeliveryLimits) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem telling_get_put (v : Telling) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem deliveryState_get_put (v : DeliveryState) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem deliveryEvent_get_put (v : DeliveryEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem deliveryEffect_get_put (v : DeliveryEffect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem deliveryRun_get_put (v : DeliveryRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

/-- info: 'Daemon.deliveryLimits_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliveryLimits_get_put
/-- info: 'Daemon.telling_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms telling_get_put
/-- info: 'Daemon.deliveryState_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliveryState_get_put
/-- info: 'Daemon.deliveryEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliveryEvent_get_put
/-- info: 'Daemon.deliveryEffect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliveryEffect_get_put
/-- info: 'Daemon.deliveryRun_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deliveryRun_get_put

end Daemon
