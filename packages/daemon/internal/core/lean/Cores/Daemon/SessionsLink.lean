import Cores.Daemon.SessionsWire

/-!
# `Daemon.SessionsLink`: the exports Go's `internal/core/daemon/leancopy` links for the composed step

`load` decodes the limits and a composed state, `step` applies one encoded `SessionsEvent` with
`stepSessions` and answers the next state followed by the effects, and `roundtrip` decodes, marks and
encodes one value of the composed step's types.
-/

namespace Daemon.SessionsLink

open Codec

@[export cores_daemon_sessions_load]
def load (b : ByteArray) : Option SessionsRun := decode b

@[export cores_daemon_sessions_step]
def step (s : SessionsRun) (b : ByteArray) : Option (SessionsRun × ByteArray) :=
  (decode (α := SessionsEvent) b).map fun e =>
    let r := stepSessions s.limits s.state e
    ({ s with state := r.1 }, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

/-- The type numbers of the round trip, in the order `sessions.go` declares the types. -/
@[export cores_daemon_sessions_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked SessionsLimits b
  | 1 => marked SessionsState b
  | 2 => marked SessionsEvent b
  | 3 => marked SessionsEffect b
  | _ => none

end Daemon.SessionsLink
