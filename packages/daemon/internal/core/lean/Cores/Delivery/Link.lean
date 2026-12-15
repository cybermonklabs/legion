import Cores.Delivery.Codec
import Cores.Delivery.Step

/-!
# `Delivery.Link`: the exports Go's `internal/core/delivery/leancopy` links

`roundtrip` answers the round trip that the Go test runs over every type of the core: decode, mark
(`Codec.Mark`), encode. The type numbers are the order of `leancopy`'s `Types`.

`load` decodes the limits and a state, which the handle keeps between events; `step` applies one
encoded event and answers the next state with the effects the step emitted.
-/

namespace Delivery.Link

open Codec

@[export cores_delivery_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Obs b
  | 1 => marked RoleEntry b
  | 2 => marked Facts b
  | 3 => marked Work b
  | 4 => marked Session b
  | 5 => marked Assignment b
  | 6 => marked Invocation b
  | 7 => marked Task b
  | 8 => marked Attempt b
  | 9 => marked Notice b
  | 10 => marked Owed b
  | 11 => marked Pending b
  | 12 => marked State b
  | 13 => marked RoleBound b
  | 14 => marked Limits b
  | 15 => marked TaskReady b
  | 16 => marked Withdrawn b
  | 17 => marked NoticeReady b
  | 18 => marked CompactAsked b
  | 19 => marked Connected b
  | 20 => marked Turn b
  | 21 => marked Background b
  | 22 => marked PromptResult b
  | 23 => marked LateRefusal b
  | 24 => marked TurnOutcome b
  | 25 => marked NoticeShown b
  | 26 => marked Rendered b
  | 27 => marked Prepared b
  | 28 => marked PromptAnswer b
  | 29 => marked AgentState b
  | 30 => marked Published b
  | 31 => marked Up b
  | 32 => marked Down b
  | 33 => marked AgentFacts b
  | 34 => marked Event b
  | 35 => marked TaskInvocation b
  | 36 => marked Prepare b
  | 37 => marked Prompt b
  | 38 => marked AgentLaunch b
  | 39 => marked Compact b
  | 40 => marked Publish b
  | 41 => marked TaskEnded b
  | 42 => marked NoticeCarried b
  | 43 => marked Need b
  | 44 => marked ReplaceAsked b
  | 45 => marked Fail b
  | 46 => marked WaitEnded b
  | 47 => marked Effect b
  | 48 => marked WorkPoint b
  | 49 => marked (List Effect) b
  | _ => none

/-- A state of the copy between events: the core's limits and its state. -/
structure Held where
  limits : Limits
  state : State

/-- `cores_delivery_load`: the limits and the state, encoded one after the other. -/
@[export cores_delivery_load]
def load (b : ByteArray) : Option Held :=
  match Wire.get (α := Limits) b.data.toList with
  | some (limits, rest) =>
    match Wire.get (α := State) rest with
    | some (state, []) => some ⟨limits, state⟩
    | _ => none
  | none => none

/-- `cores_delivery_step`: one encoded event applied to the held state; the bytes are the next
state and the effects it emitted. -/
@[export cores_delivery_step]
def step (h : Held) (b : ByteArray) : Option (Held × ByteArray) :=
  match decode (α := Event) b with
  | none => none
  | some e =>
    let (s, out) := Delivery.step h.limits h.state e
    some (⟨h.limits, s⟩, ⟨(Wire.put s (Wire.put out [])).toArray⟩)

end Delivery.Link
