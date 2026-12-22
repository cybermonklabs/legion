import Cores.Close.Codec
import Cores.Close.Rules
import Cores.Close.Faults.BrokenTable

/-!
# `Close.Link`: the exports Go's `internal/record/leancopy` links

The close core keeps no state, so it exports no load and no step. `roundtrip` decodes, marks and
encodes a value of one type for the codec's test. `judge` answers, by its kind: the close's judge
`Rules.closeWaitOf` of encoded facts (0), whether that wait is done (1), and Go's
`unicode.ToLower`, `unicode.ToUpper`, `unicode.SimpleFold` and `unicode.IsSpace` of each rune of a
span, over the copy's tables (2) and over the planted `Faults.BrokenTable` (3).
-/

namespace Close.Link

open Codec Close.Unicode

/-- The runes `start` to `start + count - 1`. -/
structure RuneSpan where
  start : Int64
  count : Int64

instance : Wire RuneSpan where
  put x rest := Wire.put x.start <| Wire.put x.count rest
  get bs := do
    let (start, bs) ← Wire.get (α := Int64) bs
    let (count, bs) ← Wire.get (α := Int64) bs
    pure (⟨start, count⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-- One rune's answers: its lower case, its upper case, its `SimpleFold` and whether it is a space.
A number that is no rune (a surrogate) answers itself thrice and no space, as Go does. -/
structure RuneAnswer where
  lower : Int64
  upper : Int64
  fold : Int64
  space : Bool

instance : Wire RuneAnswer where
  put x rest := Wire.put x.lower <| Wire.put x.upper <| Wire.put x.fold <| Wire.put x.space rest
  get bs := do
    let (lower, bs) ← Wire.get (α := Int64) bs
    let (upper, bs) ← Wire.get (α := Int64) bs
    let (fold, bs) ← Wire.get (α := Int64) bs
    let (space, bs) ← Wire.get (α := Bool) bs
    pure (⟨lower, upper, fold, space⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

def runeNumber (c : Char) : Int64 := Int64.ofNat c.val.toNat

/-- The answers for each rune of `span`, with `lower` as the lower case table. -/
def runeAnswers (lower : Array Run) (span : RuneSpan) : List RuneAnswer :=
  (List.range span.count.toNatClampNeg).map fun i =>
    let n := span.start.toNatClampNeg + i
    if n.isValidChar then
      let c := Char.ofNat n
      ⟨runeNumber (toLowerIn lower c), runeNumber (toUpper c), runeNumber (simpleFoldIn lower c), isSpace c⟩
    else ⟨Int64.ofNat n, Int64.ofNat n, Int64.ofNat n, false⟩

@[export cores_close_judge]
def judgeBytes (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => (decode (α := Rules.Facts) b).map fun f => encode (Rules.closeWaitOf f)
  | 1 => (decode (α := Rules.Facts) b).map fun f => encode (Rules.closeWaitOf f).done
  | 2 => (decode (α := RuneSpan) b).map fun span => encode (runeAnswers lowerRuns span)
  | 3 => (decode (α := RuneSpan) b).map fun span => encode (runeAnswers Faults.BrokenTable.lowerRuns span)
  | _ => none

/-- The type numbers of `leancopy`'s `KindFacts` and `KindWait`. -/
@[export cores_close_roundtrip]
def roundtrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => marked Rules.Facts b
  | 1 => marked Rules.Wait b
  | _ => none

end Close.Link
