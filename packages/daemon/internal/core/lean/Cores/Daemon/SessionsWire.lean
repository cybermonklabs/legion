import Cores.Daemon.Sessions
import Cores.Daemon.DeliveryWire
import Cores.Sessions.Codec

/-!
The byte encoding of the sessions core's place's types (`Codec.Wire`), field by field in the order the
Go structs of `internal/core/daemon/sessions.go` declare them, and the marks of their round trip
(`Codec.Mark`), as Go's `internal/core/daemon/leancopy` writes, reads and marks them. A field of the
sessions core's types uses `Cores/Sessions/Codec.lean`'s instance, and one of the delivery core's
place `DeliveryWire.lean`'s.
-/

namespace Daemon

open Codec

instance : Wire SessionsLimits where
  put x rest := Wire.put x.sessions <| Wire.put x.delivery <| Wire.put x.requests rest
  get bs := do
    let (sessions, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (requests, bs) ← Wire.get bs
    pure (⟨sessions, delivery, requests⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire SessionsState where
  put x rest := Wire.put x.sessions <| Wire.put x.delivery rest
  get bs := do
    let (sessions, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    pure (⟨sessions, delivery⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire SessionsEvent where
  put x rest := Wire.put x.kind <| Wire.put x.sessions <| Wire.put x.delivery <| Wire.put x.point rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (sessions, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (point, bs) ← Wire.get bs
    pure (⟨kind, sessions, delivery, point⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire SessionsEffect where
  put x rest :=
    Wire.put x.core <| Wire.put x.sessions <| Wire.put x.delivery <| Wire.put x.table <| Wire.put x.overflow rest
  get bs := do
    let (core, bs) ← Wire.get bs
    let (sessions, bs) ← Wire.get bs
    let (delivery, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    let (overflow, bs) ← Wire.get bs
    pure (⟨core, sessions, delivery, table, overflow⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark SessionsLimits where
  mark p x := ⟨Mark.mark (p + 1) x.sessions, Mark.mark (p + 2) x.delivery, Mark.mark (p + 3) x.requests⟩

instance : Mark SessionsState where
  mark p x := ⟨Mark.mark (p + 1) x.sessions, Mark.mark (p + 2) x.delivery⟩

instance : Mark SessionsEvent where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.sessions, Mark.mark (p + 3) x.delivery,
    Mark.mark (p + 4) x.point⟩

instance : Mark SessionsEffect where
  mark p x := ⟨Mark.mark (p + 1) x.core, Mark.mark (p + 2) x.sessions, Mark.mark (p + 3) x.delivery,
    Mark.mark (p + 4) x.table, Mark.mark (p + 5) x.overflow⟩

/-- What the composed step's link holds between events: the limits and the state. -/
structure SessionsRun where
  limits : SessionsLimits
  state : SessionsState
deriving DecidableEq, Repr, Inhabited

instance : Wire SessionsRun where
  put x rest := Wire.put x.limits <| Wire.put x.state rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    pure (⟨limits, state⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

theorem sessionsLimits_get_put (v : SessionsLimits) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem sessionsState_get_put (v : SessionsState) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem sessionsEvent_get_put (v : SessionsEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem sessionsEffect_get_put (v : SessionsEffect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem sessionsRun_get_put (v : SessionsRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

/-- info: 'Daemon.sessionsLimits_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessionsLimits_get_put
/-- info: 'Daemon.sessionsState_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessionsState_get_put
/-- info: 'Daemon.sessionsEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessionsEvent_get_put
/-- info: 'Daemon.sessionsEffect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessionsEffect_get_put
/-- info: 'Daemon.sessionsRun_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessionsRun_get_put

end Daemon
