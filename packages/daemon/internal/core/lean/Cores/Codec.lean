import Cores.Core

/-!
# `Codec`: the byte encoding the Go cores and their Lean copies share

An `Int64` is 8 bytes, little-endian two's complement. A `Bool` is one byte, 0 or 1. A count, a
string's byte length or a list's length, is an unsigned LEB128 varint, as Go's
`binary.AppendUvarint` writes it. A string is its count and its UTF-8 bytes. A list is its count and
its elements in order, so Go's nil list and empty list encode the same. A record is its fields in
the order the Go struct declares them. Go's `internal/core/leancodec` writes and reads these bytes.

`Wire.put a rest` writes `a` in front of `rest`, so encodings chain in linear time, and
`Wire.get_put` proves that reading undoes writing, whatever follows.
-/

namespace Codec

/-! ## Counts -/

def putCount (n : Nat) (rest : List UInt8) : List UInt8 :=
  if n < 128 then n.toUInt8 :: rest
  else (n % 128 + 128).toUInt8 :: putCount (n / 128) rest
termination_by n
decreasing_by omega

private def readCount (fuel : Option Nat) : List UInt8 → Option (Nat × List UInt8)
  | [] => none
  | b :: rest =>
    if fuel == some 0 then none
    else if b < 128 then some (b.toNat, rest)
    else
      match readCount (fuel.map (· - 1)) rest with
      | some (m, rest') => some (b.toNat - 128 + 128 * m, rest')
      | none => none

private theorem readCount_putCount (n : Nat) (rest : List UInt8) :
    readCount none (putCount n rest) = some (n, rest) := by
  induction n using Nat.strongRecOn with
  | _ n ih =>
    rw [putCount]
    by_cases h : n < 128
    · have : (UInt8.ofNat n).toNat = n := by simp only [UInt8.toNat_ofNat']; omega
      simp [h, readCount, UInt8.lt_iff_toNat_lt, this]
    · have hb : (UInt8.ofNat (n % 128 + 128)).toNat = n % 128 + 128 := by
        simp only [UInt8.toNat_ofNat']; omega
      have hr := ih (n / 128) (by omega)
      have h128 : ¬ (n % 128 + 128 < UInt8.toNat 128) := by
        rw [show UInt8.toNat 128 = 128 from rfl]; omega
      rw [ite_eq_right_iff.mpr (absurd · h), readCount]
      simp only [Nat.toUInt8_eq, UInt8.lt_iff_toNat_lt, hb, Option.map_none, hr,
        reduceBEq, Bool.false_eq_true, ite_false, ite_eq_right_iff.mpr (absurd · h128),
        Option.some.injEq, Prod.mk.injEq, and_true]
      omega

/-- The byte format used by Go's `binary.Uvarint`: at most ten bytes and a 64-bit value. -/
def getCount (bs : List UInt8) : Option (Nat × List UInt8) := do
  let (n, rest) ← readCount (some 10) bs
  if n < 2^64 then some (n, rest) else none

private theorem readCountFuel_putCount (fuel n : Nat) (rest : List UInt8)
    (hfit : n < 128^(fuel+1)) :
    readCount (some (fuel+1)) (putCount n rest) = some (n, rest) := by
  induction fuel generalizing n with
  | zero =>
    have h : n < 128 := by simpa using hfit
    have hb : (UInt8.ofNat n).toNat = n := by simp only [UInt8.toNat_ofNat']; omega
    rw [putCount]
    simp [h, readCount, UInt8.lt_iff_toNat_lt, hb]
  | succ fuel ih =>
    rw [putCount]
    by_cases h : n < 128
    · have hb : (UInt8.ofNat n).toNat = n := by simp only [UInt8.toNat_ofNat']; omega
      simp [h, readCount, UInt8.lt_iff_toNat_lt, hb]
    · have hb : (UInt8.ofNat (n % 128 + 128)).toNat = n % 128 + 128 := by
        simp only [UInt8.toNat_ofNat']; omega
      have hdiv : n / 128 < 128^(fuel+1) := (Nat.div_lt_iff_lt_mul (by decide)).2
        (by simpa only [Nat.pow_succ] using hfit)
      have h128 : ¬ (n % 128 + 128 < UInt8.toNat 128) := by
        rw [show UInt8.toNat 128 = 128 from rfl]; omega
      simp only [h, ite_false, readCount, Nat.toUInt8_eq, UInt8.lt_iff_toNat_lt, hb,
        h128, Option.map_some, Nat.succ_sub_one, ih _ hdiv]
      split
      · simp_all
      · simp only [Option.some.injEq, Prod.mk.injEq, and_true]
        omega

theorem getCount_putCount (n : Nat) (rest : List UInt8) (h : n < 2^64) :
    getCount (putCount n rest) = some (n, rest) := by
  have hb : n < 128^10 := by omega
  simp [getCount, readCountFuel_putCount 9 _ _ hb, h, bind, Option.bind]

example : getCount (List.replicate 10 128 ++ [0]) = none := by decide
example : getCount (List.replicate 9 128 ++ [2]) = none := by decide
example : getCount (List.replicate 9 128 ++ [0]) = some (0, []) := by decide

class CountReader where
  read : List UInt8 → Option (Nat × List UInt8)

/-- A Lean list has a mathematical `Nat` length; the algebraic stream law covers all of them. -/
instance mathematicalCounts : CountReader := ⟨readCount none⟩

@[instance_reducible]
def boundedCounts : CountReader := ⟨getCount⟩

/-- `@[nospecialize]` keeps the compiler from copying a decoder for every type it reaches. -/
@[nospecialize]
class Wire (α : Type) where
  put : α → List UInt8 → List UInt8
  get : [CountReader] → List UInt8 → Option (α × List UInt8)
  get_put : ∀ a rest, @get mathematicalCounts (put a rest) = some (a, rest)

attribute [simp] Wire.get_put

/-- The whole encoding of `a`. -/
def encode [Wire α] (a : α) : ByteArray := ⟨(Wire.put a []).toArray⟩

/-- Read exactly one value, refusing trailing bytes. -/
def decodeWith (get : List UInt8 → Option (α × List UInt8)) (b : ByteArray) : Option α :=
  match get b.data.toList with
  | some (a, []) => some a
  | _ => none

/-- A standalone value from the Go wire, where counts are 64-bit. -/
def decode [Wire α] (b : ByteArray) : Option α :=
  letI := boundedCounts
  decodeWith Wire.get b

theorem decode_encode [Wire α] (a : α) : decodeWith Wire.get (encode a) = some a := by
  simp [decodeWith, encode]

/-! ## Primitives -/

def putU64 (u : UInt64) (rest : List UInt8) : List UInt8 :=
  u.toUInt8 :: (u >>> 8).toUInt8 :: (u >>> 16).toUInt8 :: (u >>> 24).toUInt8 ::
    (u >>> 32).toUInt8 :: (u >>> 40).toUInt8 :: (u >>> 48).toUInt8 :: (u >>> 56).toUInt8 :: rest

def getU64 : List UInt8 → Option (UInt64 × List UInt8)
  | b0 :: b1 :: b2 :: b3 :: b4 :: b5 :: b6 :: b7 :: rest =>
    some (UInt64.ofNat (b0.toNat + 256 * (b1.toNat + 256 * (b2.toNat + 256 * (b3.toNat +
      256 * (b4.toNat + 256 * (b5.toNat + 256 * (b6.toNat + 256 * b7.toNat))))))), rest)
  | _ => none

theorem getU64_putU64 (u : UInt64) (rest : List UInt8) :
    getU64 (putU64 u rest) = some (u, rest) := by
  simp only [putU64, getU64, Option.some.injEq, Prod.mk.injEq, and_true]
  apply UInt64.toNat_inj.mp
  have hu := u.toNat_lt
  simp only [UInt64.toNat_ofNat', UInt64.toNat_toUInt8, UInt64.toNat_shiftRight,
    Nat.shiftRight_eq_div_pow]
  simp only [UInt64.reduceToNat, Nat.reduceMod, Nat.reducePow]
  omega

instance : Wire Int64 where
  put v rest := putU64 v.toUInt64 rest
  get bs := match getU64 bs with
    | some (u, rest) => some (u.toInt64, rest)
    | none => none
  get_put v rest := by simp [getU64_putU64]

instance : Wire Bool where
  put b rest := (if b then 1 else 0) :: rest
  get
    | x :: rest => if x = 0 then some (false, rest) else if x = 1 then some (true, rest) else none
    | [] => none
  get_put b rest := by cases b <;> simp

/-- The writer reads a string's bytes with `String.toUTF8`, never `String.toByteArray`. Lean 4.35's
`Init/Prelude.lean` declares `toByteArray`'s runtime function, `lean_string_to_utf8`, as taking the
string owned, while the runtime only borrows it, so compiled code that reads the bytes with
`toByteArray` never frees the string; `String.toUTF8` (`Init/Data/String/Defs.lean`) declares the
same function borrowed. Lean 4.36 fixes the declaration (leanprover/lean4#15654). leancodec's
`TestLeanEncodeFreesStrings` fails on the leak. -/
instance : Wire String where
  put s rest := putCount s.toUTF8.size (s.toUTF8.data.toList ++ rest)
  get bs := match CountReader.read bs with
    | some (n, rest) =>
      let body := rest.take n
      if body.length = n then
        let b : ByteArray := ⟨body.toArray⟩
        if h : b.IsValidUTF8 then some (String.fromUTF8 b h, rest.drop n) else none
      else none
    | none => none
  get_put s rest := by
    have hlen : s.toByteArray.data.toList.length = s.toByteArray.size := rfl
    have hb : ByteArray.mk s.toByteArray.data.toList.toArray = s.toByteArray := rfl
    simp only [String.toUTF8, CountReader.read, readCount_putCount, List.take_left' hlen, List.drop_left' hlen, hlen,
      ite_true, hb]
    rw [dite_eq_left_of_eq_true (eq_true s.isValidUTF8)]
    rfl

def getList [Wire α] [CountReader] : Nat → List UInt8 → Option (List α × List UInt8)
  | 0, rest => some ([], rest)
  | n + 1, rest =>
    match Wire.get (α := α) rest with
    | some (a, rest) =>
      match getList n rest with
      | some (as, rest) => some (a :: as, rest)
      | none => none
    | none => none

theorem getList_put [Wire α] (as : List α) (rest : List UInt8) :
    getList as.length (as.foldr Wire.put rest) = some (as, rest) := by
  induction as with
  | nil => rfl
  | cons a as ih => simp [getList, ih]

instance [Wire α] : Wire (List α) where
  put as rest := putCount as.length (as.foldr Wire.put rest)
  get bs := match CountReader.read bs with
    | some (n, rest) => getList n rest
    | none => none
  get_put as rest := by simp [CountReader.read, readCount_putCount, getList_put]

/-! ## `internal/core`'s effects -/

instance : Wire Core.Open where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode <| Wire.put x.owner <|
    Wire.put x.workLimit <| Wire.put x.until rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (subject, bs) ← Wire.get bs
    let (episode, bs) ← Wire.get bs
    let (owner, bs) ← Wire.get bs
    let (workLimit, bs) ← Wire.get bs
    let (u, bs) ← Wire.get bs
    pure ({ kind, subject, episode, owner, workLimit, «until» := u }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Core.Close where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode <|
    Wire.put x.outcome rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (subject, bs) ← Wire.get bs
    let (episode, bs) ← Wire.get bs
    let (outcome, bs) ← Wire.get bs
    pure ({ kind, subject, episode, outcome }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Core.Moot where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode <| Wire.put x.by_ rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (subject, bs) ← Wire.get bs
    let (episode, bs) ← Wire.get bs
    let (by_, bs) ← Wire.get bs
    pure ({ kind, subject, episode, by_ }, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Each instance's law, by name -/

theorem int64_get_put (v : Int64) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem bool_get_put (v : Bool) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem string_get_put (v : String) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem list_get_put [Wire α] (v : List α) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem open_get_put (v : Core.Open) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem close_get_put (v : Core.Close) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem moot_get_put (v : Core.Moot) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-! ## Marks

The round trip a Go test runs over a core's types returns each value marked by place: a record at
place `p` marks its field `j` (the first is 1) at `p + j`, a list at place `p` marks its element `k`
(the first is 0) at `p + k`, a string gains `#` and its place, an `Int64` its place, and a `Bool`
at an odd place is negated. The round trip marks the whole value at place 1. Go marks its value
the same way and compares, so a Go writer and reader that agree with each other but swap two fields,
reverse a list or reverse a number's bytes still disagree with the copy. A one-bit mark cannot tell
apart two `Bool` fields whose places have the same parity; a swap of those is left to the step's
comparison, where the copy reads each field by what it means.
-/

/-- `@[nospecialize]`, as `Wire` is. -/
@[nospecialize]
class Mark (α : Type) where
  mark : Nat → α → α

instance : Mark String := ⟨fun i s => s ++ "#" ++ toString i⟩
instance : Mark Int64 := ⟨fun i v => v + Int64.ofNat i⟩
instance : Mark Bool := ⟨fun i b => if i % 2 = 1 then !b else b⟩
def markList [Mark α] : Nat → List α → List α
  | _, [] => []
  | p, a :: as => Mark.mark p a :: markList (p + 1) as

instance [Mark α] : Mark (List α) := ⟨markList⟩

instance : Mark Core.Open where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode,
    Mark.mark (p + 4) x.owner, Mark.mark (p + 5) x.workLimit, Mark.mark (p + 6) x.until⟩

instance : Mark Core.Close where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode,
    Mark.mark (p + 4) x.outcome⟩

instance : Mark Core.Moot where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode,
    Mark.mark (p + 4) x.by_⟩

/-- What a round-trip export answers: the encoding of the decoded value, marked at place 1. -/
def marked (α : Type) [Wire α] [Mark α] (b : ByteArray) : Option ByteArray :=
  (decode (α := α) b).map fun a => encode (Mark.mark 1 a)

/-! ## The axioms check: `lake build` fails when a law rests on any other axiom -/

/-- info: 'Codec.decode_encode' depends on axioms: [propext] -/
#guard_msgs in #print axioms decode_encode
/-- info: 'Codec.getCount_putCount' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms getCount_putCount
/-- info: 'Codec.getU64_putU64' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms getU64_putU64
/-- info: 'Codec.getList_put' depends on axioms: [propext] -/
#guard_msgs in #print axioms getList_put
/-- info: 'Codec.int64_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms int64_get_put
/-- info: 'Codec.bool_get_put' depends on axioms: [propext] -/
#guard_msgs in #print axioms bool_get_put
/-- info: 'Codec.string_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms string_get_put
/-- info: 'Codec.list_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms list_get_put
/-- info: 'Codec.open_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_get_put
/-- info: 'Codec.close_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_get_put
/-- info: 'Codec.moot_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_get_put

end Codec
