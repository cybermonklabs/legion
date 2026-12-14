import Cores.Sessions.RoundTrip
import Cores.Sessions.Step

/-!
# `Sessions.Link`: the exports Go's `internal/core/sessions/leancopy` links

`load` reads the `Limits` and then the `State` a comparison starts from; the handle keeps both.
`step` reads one `Event`, applies `Sessions.step`, keeps the next state, and answers the encoding of
the next state followed by the list of effects. `roundtrip` is the codec round trip over each type
of the core (`Sessions.roundtrip`).
-/

namespace Sessions.Link

open Codec

/-- What the handle keeps between events: the limits and the state. -/
structure Held where
  limits : Limits
  state : State

@[export cores_sessions_load]
def load (b : ByteArray) : Option Held :=
  match Wire.get (α := Limits) b.data.toList with
  | some (limits, rest) =>
    match Wire.get (α := State) rest with
    | some (state, []) => some { limits, state }
    | _ => none
  | none => none

@[export cores_sessions_step]
def step (h : Held) (b : ByteArray) : Option (Held × ByteArray) :=
  (decode (α := Event) b).map fun e =>
    let (s, effects) := Sessions.step h.limits h.state e
    ({ h with state := s }, ⟨(Wire.put s (Wire.put effects [])).toArray⟩)

@[export cores_sessions_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  Sessions.roundtrip kind b

end Sessions.Link
