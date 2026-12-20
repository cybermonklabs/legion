import Cores.Codec

/-!
# `Core.Link`: the exports Go's `internal/core/leancopy` links

The shared leaf has no state, so it exports only the round trip that Go's
`internal/core/leancodec` test runs over each of its types: decode, mark (`Codec.Mark`), encode.
-/

namespace Core.Link

open Codec

/-- The type numbers of `leancodec`'s test: one per type of the leaf, and one per primitive. -/
@[export cores_core_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Int64 b
  | 1 => marked Bool b
  | 2 => marked String b
  | 3 => marked (List Int64) b
  | 4 => marked (List String) b
  | 5 => marked Core.Open b
  | 6 => marked Core.Close b
  | 7 => marked Core.Moot b
  | _ => none

end Core.Link
