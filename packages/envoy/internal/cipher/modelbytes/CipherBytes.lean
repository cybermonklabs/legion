import Init

namespace CipherBytes

def toBytes (s : String) : ByteArray :=
  ByteArray.mk (s.toList.map (fun c => c.toNat.toUInt8)).toArray

def fromBytes (bs : List UInt8) : String :=
  String.ofList (bs.map fun b => Char.ofNat b.toNat)

def fromUnicode (s : String) : String := fromBytes s.toUTF8.toList

def utf8Segments (s : String) : List (Option Char × String) :=
  let b := toBytes s
  let rec go : Nat → Nat → List (Option Char × String)
    | 0, _ => []
    | fuel + 1, i =>
      if i < b.size then
        let c := b.utf8DecodeChar? i
        let next := i + (c.map Char.utf8Size).getD 1
        (c, fromBytes (b.extract i next).toList) :: go fuel next
      else []
  go b.size 0

end CipherBytes
