/-!
# Go's strings, as `Evaluate`'s call tree reads them

Exact copies, for every Lean `String`, of the standard library functions `Evaluate`, `ProjectRule`
and the `record` functions they call read a string with: `unicode.IsSpace`, `strings.TrimSpace`,
`strings.Fields`, `strings.CutPrefix` and `strings.Contains` of one character, and
`fold.ASCII`. A Lean `String` is valid UTF-8, so the branches of the Go functions that read a byte
that is no rune are never taken here: the comparison sends valid UTF-8 alone.
-/
namespace Policy

/-- Go's `unicode.IsSpace`: in Latin-1, `\t`, `\n`, `\v`, `\f`, `\r`, space, U+0085 and U+00A0;
above it, the rest of Unicode's White_Space: U+1680, U+2000 to U+200A, U+2028, U+2029, U+202F,
U+205F and U+3000. -/
def goIsSpace (c : Char) : Bool :=
  let r := c.toNat
  if r ≤ 0xFF then
    r == 0x09 || r == 0x0A || r == 0x0B || r == 0x0C || r == 0x0D || r == 0x20 || r == 0x85 || r == 0xA0
  else
    r == 0x1680 || (0x2000 ≤ r && r ≤ 0x200A) || r == 0x2028 || r == 0x2029 || r == 0x202F ||
      r == 0x205F || r == 0x3000

/-- Go's `strings.TrimSpace`: every leading and trailing rune `unicode.IsSpace` takes cut off. -/
def trimSpace (s : String) : String :=
  String.ofList ((s.toList.dropWhile goIsSpace).reverse.dropWhile goIsSpace).reverse

/-- Go's `strings.Fields`: the runs of runes between runs of `unicode.IsSpace`, none empty. -/
def fields (s : String) : List String :=
  go s.toList []
where
  /-- `cur` is the run being read, last rune first. -/
  go : List Char → List Char → List String
    | [], cur => if cur.isEmpty then [] else [String.ofList cur.reverse]
    | c :: cs, cur =>
      if goIsSpace c then
        if cur.isEmpty then go cs [] else String.ofList cur.reverse :: go cs []
      else go cs (c :: cur)

/-- `fold.ASCII`: `A`-`Z` lowered and every other character kept. -/
def foldASCII (s : String) : String := s.map Char.toLower

/-- Go's `strings.CutPrefix`: what follows `pre`, where `s` opens with it. -/
def cutPrefix (s pre : String) : Option String :=
  if pre.toList.isPrefixOf s.toList then some (String.ofList (s.toList.drop pre.length)) else none

end Policy
