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
