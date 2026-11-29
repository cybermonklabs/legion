/-!
A JSON reader and writer over Lean's core library alone. `Lean.Data.Json` would do, but it lives in
the `Lean` package, and a module importing it makes Lean's initializer call `lean_initialize`, which
links the compiler itself (`libLean.a`, 298 MB, and `libleancpp.a`) into the Go binary. Only what
the Go side writes is read: objects, arrays, strings, integers, `true`, `false` and `null`.
-/
namespace Classify.Json

inductive J where
  | null
  | bool (b : Bool)
  | num (n : Int)
  | str (s : String)
  | arr (xs : List J)
  | obj (kvs : List (String × J))
  deriving Inhabited

def J.get (j : J) (k : String) : J :=
  match j with
  | .obj kvs => (kvs.lookup k).getD .null
  | _ => .null

/-! ### Reading -/

abbrev Parser := ByteArray → Nat → Except String (J × Nat)

def isWs (c : UInt8) : Bool := c == 32 || c == 9 || c == 10 || c == 13

def skipWs (b : ByteArray) (i : Nat) : Nat :=
  let rec go (i : Nat) (fuel : Nat) : Nat :=
    match fuel with
    | 0 => i
    | fuel + 1 => if h : i < b.size then (if isWs b[i] then go (i + 1) fuel else i) else i
  go i (b.size - i)

def hexVal (c : UInt8) : Option Nat :=
  if c ≥ 48 && c ≤ 57 then some (c.toNat - 48)
  else if c ≥ 97 && c ≤ 102 then some (c.toNat - 87)
  else if c ≥ 65 && c ≤ 70 then some (c.toNat - 55)
  else none

def hex4 (b : ByteArray) (i : Nat) : Option Nat := do
  if i + 4 > b.size then none
  let a ← hexVal b[i]!
  let c ← hexVal b[i+1]!
  let d ← hexVal b[i+2]!
  let e ← hexVal b[i+3]!
  return a * 4096 + c * 256 + d * 16 + e

def pushChar (acc : ByteArray) (cp : Nat) : ByteArray :=
  (String.utf8EncodeChar (Char.ofNat cp)).foldl (fun a x => a.push x) acc

/-- The string whose opening quote is just before `i`. -/
partial def readStr (b : ByteArray) (i : Nat) (acc : ByteArray) : Except String (String × Nat) :=
  if h : i < b.size then
    let c := b[i]
    if c == 34 then
      match String.fromUTF8? acc with
      | some s => .ok (s, i + 1)
      | none => .error "string is not UTF-8"
    else if c == 92 then
      if h2 : i + 1 < b.size then
        let e := b[i+1]
        if e == 117 then
          match hex4 b (i + 2) with
          | none => .error "bad \\u escape"
          | some u =>
            if u ≥ 0xD800 && u < 0xDC00 && i + 12 ≤ b.size && b[i+6]! == 92 && b[i+7]! == 117 then
              match hex4 b (i + 8) with
              | some l =>
                if l ≥ 0xDC00 && l < 0xE000 then
                  readStr b (i + 12) (pushChar acc (0x10000 + (u - 0xD800) * 1024 + (l - 0xDC00)))
                else readStr b (i + 6) (pushChar acc 0xFFFD)
              | none => readStr b (i + 6) (pushChar acc 0xFFFD)
            else if u ≥ 0xD800 && u < 0xE000 then readStr b (i + 6) (pushChar acc 0xFFFD)
            else readStr b (i + 6) (pushChar acc u)
        else
          let out : Option UInt8 :=
            if e == 34 then some 34 else if e == 92 then some 92 else if e == 47 then some 47
            else if e == 98 then some 8 else if e == 102 then some 12 else if e == 110 then some 10
            else if e == 114 then some 13 else if e == 116 then some 9 else none
          match out with
          | some o => readStr b (i + 2) (acc.push o)
          | none => .error "bad escape"
      else .error "unterminated escape"
    else readStr b (i + 1) (acc.push c)
  else .error "unterminated string"

def readNum (b : ByteArray) (i : Nat) : Except String (J × Nat) :=
  let neg := i < b.size && b[i]! == 45
  let start := if neg then i + 1 else i
  let rec go (j : Nat) (acc : Nat) (fuel : Nat) : Nat × Nat :=
    match fuel with
    | 0 => (j, acc)
    | fuel + 1 =>
      if h : j < b.size then
        let c := b[j]
        if c ≥ 48 && c ≤ 57 then go (j + 1) (acc * 10 + (c.toNat - 48)) fuel else (j, acc)
      else (j, acc)
  let (j, v) := go start 0 (b.size - start)
  if j == start then .error "bad number"
  else if j < b.size && (b[j]! == 46 || b[j]! == 101 || b[j]! == 69) then .error "only integers are read"
  else .ok (.num (if neg then -(v : Int) else (v : Int)), j)

def lit (b : ByteArray) (i : Nat) (word : String) (v : J) : Except String (J × Nat) :=
  let w := word.toUTF8
  if i + w.size ≤ b.size && (List.range w.size).all (fun k => b[i+k]! == w[k]!) then .ok (v, i + w.size)
  else .error s!"expected {word}"

mutual
partial def readValue (b : ByteArray) (i : Nat) : Except String (J × Nat) := do
  let i := skipWs b i
  if h : i < b.size then
    let c := b[i]
    if c == 123 then readObj b (skipWs b (i + 1)) #[]
    else if c == 91 then readArr b (skipWs b (i + 1)) #[]
    else if c == 34 then
      let (s, j) ← readStr b (i + 1) ByteArray.empty
      return (.str s, j)
    else if c == 116 then lit b i "true" (.bool true)
    else if c == 102 then lit b i "false" (.bool false)
    else if c == 110 then lit b i "null" .null
    else readNum b i
  else .error "unexpected end"

partial def readArr (b : ByteArray) (i : Nat) (acc : Array J) : Except String (J × Nat) := do
  if i < b.size && b[i]! == 93 then return (.arr acc.toList, i + 1)
  let (v, j) ← readValue b i
  let j := skipWs b j
  if j < b.size && b[j]! == 44 then readArr b (skipWs b (j + 1)) (acc.push v)
  else if j < b.size && b[j]! == 93 then return (.arr (acc.push v).toList, j + 1)
  else .error "bad array"

partial def readObj (b : ByteArray) (i : Nat) (acc : Array (String × J)) : Except String (J × Nat) := do
  if i < b.size && b[i]! == 125 then return (.obj acc.toList, i + 1)
  if !(i < b.size && b[i]! == 34) then .error "bad object key"
  let (k, j) ← readStr b (i + 1) ByteArray.empty
  let j := skipWs b j
  if !(j < b.size && b[j]! == 58) then .error "missing colon"
  let (v, j) ← readValue b (j + 1)
  let j := skipWs b j
  if j < b.size && b[j]! == 44 then readObj b (skipWs b (j + 1)) (acc.push (k, v))
  else if j < b.size && b[j]! == 125 then return (.obj (acc.push (k, v)).toList, j + 1)
  else .error "bad object"
end

def parse (s : String) : Except String J := do
  let b := s.toUTF8
  let (v, i) ← readValue b 0
  if skipWs b i != b.size then .error "trailing bytes" else return v

/-! ### Writing -/

def hexDigit (n : Nat) : Char := "0123456789abcdef".toList[n % 16]!

def escapeInto (out : String) (s : String) : String :=
  let out := s.foldl (fun out c =>
    if c == '"' then out ++ "\\\""
    else if c == '\\' then out ++ "\\\\"
    else if c.toNat < 32 then (out ++ "\\u00").push (hexDigit (c.toNat / 16)) |>.push (hexDigit c.toNat)
    else out.push c) (out.push '"')
  out.push '"'

partial def J.render (out : String) : J → String
  | .null => out ++ "null"
  | .bool true => out ++ "true"
  | .bool false => out ++ "false"
  | .num n => out ++ toString n
  | .str s => escapeInto out s
  | .arr xs =>
    let (out, _) := xs.foldl (fun (acc : String × Bool) x =>
      let out := if acc.2 then acc.1.push ',' else acc.1
      (J.render out x, true)) (out.push '[', false)
    out.push ']'
  | .obj kvs =>
    let (out, _) := kvs.foldl (fun (acc : String × Bool) kv =>
      let out := if acc.2 then acc.1.push ',' else acc.1
      (J.render ((escapeInto out kv.1).push ':') kv.2, true)) (out.push '{', false)
    out.push '}'

def J.compress (j : J) : String := J.render "" j

end Classify.Json
