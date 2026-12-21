import Cores.Notice.Carrier
import Cores.Notice.Step
import Cores.Notice.Wire

/-!
# `Notice.Link`: the exports Go's `internal/core/notice/leancopy` links

`load` decodes the limits and a state, `step` applies one encoded `Event` with the model's `step`
and answers the next state followed by the effects, and `roundtrip` decodes, marks and encodes one
value of the notice core's types.
-/

namespace Notice.Link

open Codec

@[export cores_notice_load]
def load (b : ByteArray) : Option NoticeRun := decode b

@[export cores_notice_step]
def step (s : NoticeRun) (b : ByteArray) : Option (NoticeRun × ByteArray) :=
  (decode (α := Event) b).map fun e =>
    let r := Notice.step s.limits s.state e
    ({ s with state := r.1 }, ⟨(Wire.put r.1 (Wire.put r.2 [])).toArray⟩)

private def getCarrierEvent (bytes : List UInt8) : Option (CarrierEvent × List UInt8) := do
  let (tag, bytes) ← getCount bytes
  match tag with
  | 0 =>
    let (e, rest) ← Wire.get (α := Event) bytes
    pure (.notice e, rest)
  | 1 =>
    let (id, bytes) ← getCount bytes
    let (tag, bytes) ← getCount bytes
    let (at_, rest) ← getCount bytes
    match tag with
    | 0 => pure (.failed id .issue at_, rest)
    | 1 => pure (.failed id .alert at_, rest)
    | _ => none
  | _ => none

private def putContribution : Option OutageContribution → List UInt8
  | none => putCount 0 []
  | some x =>
    let tag := match x.carrier with | .issue => 0 | .alert => 1
    putCount 1 (putCount x.id (putCount tag []))

/-- Apply an ordinary notice event or a carrier failure, returning the contribution separately. -/
@[export cores_notice_carrier_step]
def carrierStep (s : NoticeRun) (b : ByteArray) : Option (NoticeRun × ByteArray) :=
  match getCarrierEvent b.data.toList with
  | some (e, []) =>
    let r := Notice.carrierStep s.limits s.state e
    let out := Wire.put r.state (Wire.put r.effects (putContribution r.outage))
    some ({ s with state := r.state }, ⟨out.toArray⟩)
  | _ => none

/-- The type numbers of the round trip that `leancopy`'s test runs. -/
@[export cores_notice_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Limits b
  | 1 => marked Target b
  | 2 => marked Holder b
  | 3 => marked Notice b
  | 4 => marked State b
  | 5 => marked Event b
  | 6 => marked Effect b
  | _ => none

end Notice.Link
