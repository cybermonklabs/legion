import Cores.AgentSession.Step
import Cores.AgentSession.Wire

/-!
# `AgentSession.Link`: the exports Go's `internal/core/agentsession/leancopy` links

`load` decodes the checkpoint layout (an `Int64`) followed by its `core_state`; `step` applies one encoded `Event`
with `step` and answers the next state followed by the effects, and `roundtrip` decodes, marks and
encodes one value of the core's types. Its last two numbers answer the rules outside `Step` for the
comparison: `accept` of a head, a write and a time, and `admit` of an entry.
-/

namespace AgentSession.Link

open Codec

/-- What the comparison asks `accept`: a head, a write and the database clock. -/
structure AcceptCase where
  head : Head
  write : Write
  now : Int64

instance : Wire AcceptCase where
  put x rest := Wire.put x.head <| Wire.put x.write <| Wire.put x.now rest
  get bs := do
    let (head, bs) ← Wire.get (α := Head) bs
    let (write, bs) ← Wire.get bs
    let (now, bs) ← Wire.get bs
    pure (⟨head, write, now⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

@[export cores_agentsession_load]
def load (b : ByteArray) : Option State :=
  letI := boundedCounts
  decodeWith (fun bs => do
    let (version, rest) ← Wire.get (α := Int64) bs
    getCheckpointState version rest) b

@[export cores_agentsession_step]
def stepExport (s : State) (b : ByteArray) : Option (State × ByteArray) :=
  (decode (α := Event) b).map fun e =>
    let r := step s e
    (r.1, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

/-- The type numbers of the round trip `leancopy`'s test runs, then the two rules. -/
@[export cores_agentsession_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked State b
  | 1 => marked Call b
  | 2 => marked ToolCall b
  | 3 => marked Event b
  | 4 => marked Effect b
  | 5 => (decode (α := AcceptCase) b).map fun c => encode (accept c.head c.write c.now)
  | 6 => (decode (α := Entry) b).map fun e => encode (admit e)
  | _ => none

end AgentSession.Link
