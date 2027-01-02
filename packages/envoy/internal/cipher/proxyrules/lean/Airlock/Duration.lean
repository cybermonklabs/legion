import CipherBytes

/-!
# Go's `time.ParseDuration`

`CheckKind` refuses a kind's `max_grant` that `time.ParseDuration` refuses or reads as less than a
second. This is an exact copy of `time.ParseDuration` and the two helpers it calls
(`leadingInt`, `leadingFraction`) on the string's UTF-8 bytes, as the Go reads them: every `uint64`
the Go computes is a `Nat` here, and the one sum that can pass 2^64 (`d += v`, two components of
exactly 2^63 nanoseconds each) wraps as the Go's does. A fraction is scaled in `Float`, Lean's IEEE
754 binary64, with the same three operations in the same order as the Go's `float64`. The error
text is no part of the copy: `CheckKind` reads only whether there is an error.
-/
namespace Airlock

def isDigitByte (c : UInt8) : Bool := 48 ≤ c && c ≤ 57

/-- Go's `leadingInt`: the leading `[0-9]*` as a number and the bytes after it, or `none` where
the number passes 2^63. -/
def leadingInt : List UInt8 → Nat → Option (Nat × List UInt8)
  | [], x => some (x, [])
  | c :: cs, x =>
    if !isDigitByte c then some (x, c :: cs)
    else if x > 2 ^ 63 / 10 then none
    else
      let x := x * 10 + (c.toNat - 48)
      if x > 2 ^ 63 then none else leadingInt cs x

/-- Go's `leadingFraction`: the leading `[0-9]*` after a period as a number, the power of ten it
is scaled by, and the bytes after it. Past 2^63 it stops taking digits and does not fail. -/
def leadingFraction : List UInt8 → Nat → Float → Bool → Nat × Float × List UInt8
  | [], x, scale, _ => (x, scale, [])
  | c :: cs, x, scale, overflow =>
    if !isDigitByte c then (x, scale, c :: cs)
    else if overflow then leadingFraction cs x scale true
    else if x > (2 ^ 63 - 1) / 10 then leadingFraction cs x scale true
    else
      let y := x * 10 + (c.toNat - 48)
      if y > 2 ^ 63 then leadingFraction cs x scale true
      else leadingFraction cs y (scale * 10) false

/-- Go's `unitMap`: the nanoseconds of a unit, read from its bytes. `µs` is U+00B5 MICRO SIGN and
`μs` U+03BC GREEK SMALL LETTER MU, each followed by `s`. -/
def unitOf (u : List UInt8) : Option Nat :=
  if u == [110, 115] then some 1
  else if u == [117, 115] then some 1000
  else if u == [0xC2, 0xB5, 115] then some 1000
  else if u == [0xCE, 0xBC, 115] then some 1000
  else if u == [109, 115] then some 1000000
  else if u == [115] then some 1000000000
  else if u == [109] then some 60000000000
  else if u == [104] then some 3600000000000
  else none

/-- A byte that ends a unit: a period or a digit. -/
def endsUnit (c : UInt8) : Bool := c == 46 || isDigitByte c

/-- The loop of Go's `ParseDuration` over the components after the sign: `d` is the sum so far,
`fuel` bounds the components (each takes at least one byte), and the answer is the sum or
`none` where the Go returns an error. -/
def durationComponents : Nat → List UInt8 → Nat → Option Nat
  | 0, _, _ => none
  | _ + 1, [], d => some d
  | fuel + 1, c :: cs, d => do
    let s := c :: cs
    if !endsUnit c then none
    let (v, s1) ← leadingInt s 0
    let pre := s1.length != s.length
    let (f, scale, s2, post) :=
      match s1 with
      | 46 :: rest =>
        let (f, scale, s2) := leadingFraction rest 0 1 false
        (f, scale, s2, s2.length != rest.length)
      | _ => (0, 1, s1, false)
    if !pre && !post then none
    let u := s2.takeWhile (!endsUnit ·)
    if u.isEmpty then none
    let unit ← unitOf u
    if v > 2 ^ 63 / unit then none
    let v := v * unit
    let v ←
      if f > 0 then
        let v := v + (Float.toUInt64 (UInt64.toFloat f.toUInt64 * (UInt64.toFloat unit.toUInt64 / scale))).toNat
        if v > 2 ^ 63 then none else some v
      else some v
    let d := (d + v) % 2 ^ 64
    if d > 2 ^ 63 then none
    durationComponents fuel (s2.drop u.length) d

/-- Go's `time.ParseDuration`: the duration in nanoseconds, or `none` where the Go returns an
error. -/
def parseDuration (str : String) : Option Int :=
  let bytes := (CipherBytes.toBytes str).toList
  let (neg, s) :=
    match bytes with
    | 45 :: rest => (true, rest)
    | 43 :: rest => (false, rest)
    | _ => (false, bytes)
  if s == [48] then some 0
  else if s.isEmpty then none
  else do
    let d ← durationComponents (s.length + 1) s 0
    if neg then some (-(d : Int))
    else if d > 2 ^ 63 - 1 then none
    else some d

private def decimalDuration (whole frac scale : Nat) : String :=
  if frac == 0 then toString whole
  else
    let digits := (toString (scale + frac)).toList.drop 1
    toString whole ++ "." ++ String.ofList ((digits.reverse.dropWhile (· == '0')).reverse)

def durationString (n : Int) : String :=
  let u := n.natAbs
  let sign := if n < 0 then "-" else ""
  sign ++
    if u == 0 then "0s"
    else if u < 1000 then s!"{u}ns"
    else if u < 1000000 then decimalDuration (u / 1000) (u % 1000) 1000 ++ CipherBytes.fromUnicode "µs"
    else if u < 1000000000 then
      decimalDuration (u / 1000000) (u % 1000000) 1000000 ++ "ms"
    else
      let s := u / 1000000000
      let h := s / 3600
      let m := s / 60 % 60
      (if h == 0 then "" else s!"{h}h") ++
      (if s < 60 then "" else s!"{m}m") ++
      decimalDuration (s % 60) (u % 1000000000) 1000000000 ++ "s"

end Airlock
