import CipherBytes

namespace Policy

def goIsSpace (c : Char) : Bool :=
  let r := c.toNat
  if r ≤ 0xFF then
    r == 0x09 || r == 0x0A || r == 0x0B || r == 0x0C || r == 0x0D || r == 0x20 || r == 0x85 || r == 0xA0
  else
    r == 0x1680 || (0x2000 ≤ r && r ≤ 0x200A) || r == 0x2028 || r == 0x2029 || r == 0x202F ||
      r == 0x205F || r == 0x3000

def segmentIsSpace (segment : Option Char × String) : Bool :=
  (segment.1.map goIsSpace).getD false

def trimSpace (s : String) : String :=
  let leadingTrimmed := (CipherBytes.utf8Segments s).dropWhile segmentIsSpace
  let trimmed := (leadingTrimmed.reverse.dropWhile segmentIsSpace).reverse
  String.join (trimmed.map Prod.snd)

def fields (s : String) : List String :=
  go (CipherBytes.utf8Segments s) []
where
  go : List (Option Char × String) → List String → List String
    | [], cur => if cur.isEmpty then [] else [String.join cur.reverse]
    | segment :: rest, cur =>
      if segmentIsSpace segment then
        if cur.isEmpty then go rest [] else String.join cur.reverse :: go rest []
      else go rest (segment.2 :: cur)

def foldASCII (s : String) : String :=
  s.map fun c => if 65 ≤ c.toNat && c.toNat ≤ 90 then Char.ofNat (c.toNat + 32) else c

def cutPrefix (s pre : String) : Option String :=
  if pre.toList.isPrefixOf s.toList then some (String.ofList (s.toList.drop pre.length)) else none

end Policy
