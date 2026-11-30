import Airlock.PrintTable

/-!
# Go's text, as the airlock's refusals write it

`Validate` and `CheckKind` name the value they refuse with `fmt`'s `%q`, which is
`strconv.Quote`: a double-quoted Go string literal. These are exact copies of it, and of the
`strconv.IsPrint` it reads, for every Lean `String`. A Lean `String` is valid UTF-8, so the branch
of `strconv.Quote` that writes a byte that is no rune as `\x..` is never taken here, and neither is
the one for a rune that is no valid code point.
-/
namespace Airlock

/-- `strconv.IsPrint`: whether code point `r` is one of the ranges `printRanges` holds, which
`TestThePrintTableIsStrconvIsPrint` holds to `strconv.IsPrint` of the Go that runs it. -/
def goIsPrint (r : Nat) : Bool := printRanges.any fun (lo, hi) => lo ≤ r && r ≤ hi

/-- The lowercase hex digit of `n`'s low four bits, `strconv`'s `lowerhex`. -/
def lowerHex (n : Nat) : Char := "0123456789abcdef".toList.getD (n % 16) '0'

/-- `digits` lowercase hex digits of `n`, the most significant first, as `appendEscapedRune`
writes them from bit `4 * (digits - 1)` down. -/
def hexDigits (digits n : Nat) : String :=
  String.ofList ((List.range digits).reverse.map fun i => lowerHex (n / 16 ^ i))

/-- `strconv.appendEscapedRune` for a double quote, `ASCIIonly` and `graphicOnly` false, as
`strconv.Quote` calls it: a quote or a backslash is backslashed, a printable rune is itself, and
every other rune is its escape. -/
def escapeRune (c : Char) : String :=
  let r := c.toNat
  if c == '"' || c == '\\' then String.ofList ['\\', c]
  else if goIsPrint r then c.toString
  else if r == 7 then "\\a"
  else if r == 8 then "\\b"
  else if r == 12 then "\\f"
  else if r == 10 then "\\n"
  else if r == 13 then "\\r"
  else if r == 9 then "\\t"
  else if r == 11 then "\\v"
  else if r < 32 || r == 0x7f then "\\x" ++ hexDigits 2 r
  else if r < 0x10000 then "\\u" ++ hexDigits 4 r
  else "\\U" ++ hexDigits 8 r

/-- `strconv.Quote`, and so `fmt`'s `%q` of a string. -/
def goQuote (s : String) : String := "\"" ++ String.join (s.toList.map escapeRune) ++ "\""

end Airlock
