namespace Airlock

structure Allow where
  method : String
  pathPrefix : Option String := none
  pathExact : Option String := none
  queryExact : Option String := none
  host : Option String := none
  deriving Repr, BEq

structure Kind where
  name : String
  hosts : List String
  headers : Option (List String) := none
  allow : Option (List Allow) := none
  deriving Repr

structure Binding where
  name : String
  kind : String
  way : String
  allow : Option (List Allow) := none
  inline : Option Kind := none
  deriving Repr

structure Rules where
  kinds : List Kind
  names : List Binding
  deriving Repr

structure Grant where
  secret : String
  placeholder : String
  deriving Repr

structure Request where
  connectHost : String
  connectPort : Nat
  sni : String
  hostHeader : String
  method : String
  path : String
  rawPath : String
  headers : List (String × String)
  query : String
  body : String
  deriving Repr

inductive Decision where
  | allow
  | refuse (reason : String)
  deriving Repr, BEq

def lowerAscii (s : String) : String := s.map Char.toLower

def containsL : List Char → List Char → Bool
  | [], pat => pat.isEmpty
  | c :: cs, pat => pat.isPrefixOf (c :: cs) || containsL cs pat

def contains (s pat : String) : Bool := containsL s.toList pat.toList

def replaceL (pat rep : List Char) : Nat → List Char → List Char
  | 0, s => s
  | _ + 1, [] => []
  | n + 1, c :: cs =>
    if !pat.isEmpty && pat.isPrefixOf (c :: cs) then
      rep ++ replaceL pat rep n ((c :: cs).drop pat.length)
    else c :: replaceL pat rep n cs

def replaceAll (s pat rep : String) : String :=
  String.ofList (replaceL pat.toList rep.toList s.length s.toList)

def trimOWS (cs : List Char) : List Char :=
  let ows : Char → Bool := fun c => c == ' ' || c == '\t'
  ((cs.dropWhile ows).reverse.dropWhile ows).reverse

def b64Val (c : Char) : Option Nat :=
  if 'A' ≤ c ∧ c ≤ 'Z' then some (c.toNat - 'A'.toNat)
  else if 'a' ≤ c ∧ c ≤ 'z' then some (c.toNat - 'a'.toNat + 26)
  else if '0' ≤ c ∧ c ≤ '9' then some (c.toNat - '0'.toNat + 52)
  else if c = '+' then some 62
  else if c = '/' then some 63
  else none

def b64Alphabet : String := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

def b64Char (n : Nat) : Char := (b64Alphabet.toList.getD (n % 64) 'A')

def byte (n : Nat) : UInt8 := (n % 256).toUInt8

def decodeQuads : List Char → Option (List UInt8)
  | [] => some []
  | [a, b, '=', '='] => do
    let x ← b64Val a; let y ← b64Val b
    pure [byte (x * 4 + y / 16)]
  | [a, b, c, '='] => do
    let x ← b64Val a; let y ← b64Val b; let z ← b64Val c
    pure [byte (x * 4 + y / 16), byte ((y % 16) * 16 + z / 4)]
  | a :: b :: c :: d :: rest => do
    let x ← b64Val a; let y ← b64Val b; let z ← b64Val c; let w ← b64Val d
    let tail ← decodeQuads rest
    pure (byte (x * 4 + y / 16) :: byte ((y % 16) * 16 + z / 4) :: byte ((z % 4) * 64 + w) :: tail)
  | _ => none

def b64Decode (cs : List Char) : Option (List UInt8) :=
  decodeQuads (cs.filter fun c => c != '\r' && c != '\n')

def encodeL : List UInt8 → List Char
  | [] => []
  | [a] =>
    let x := a.toNat
    [b64Char (x / 4), b64Char ((x % 4) * 16), '=', '=']
  | [a, b] =>
    let x := a.toNat; let y := b.toNat
    [b64Char (x / 4), b64Char ((x % 4) * 16 + y / 16), b64Char ((y % 16) * 4), '=']
  | a :: b :: c :: rest =>
    let x := a.toNat; let y := b.toNat; let z := c.toNat
    b64Char (x / 4) :: b64Char ((x % 4) * 16 + y / 16) :: b64Char ((y % 16) * 4 + z / 64) ::
      b64Char (z % 64) :: encodeL rest

def b64Encode (s : String) : String := String.ofList (encodeL s.toUTF8.toList)

def basicPayload (v : String) : Option String :=
  let cs := v.toList
  if cs.length > 6 && lowerAscii (String.ofList (cs.take 6)) == "basic " then
    match b64Decode (trimOWS (cs.drop 6)) with
    | some bytes => String.fromUTF8? (ByteArray.mk bytes.toArray)
    | none => none
  else none

def mentions (value v : String) : Bool :=
  contains v value || match basicPayload v with
    | some d => contains d value
    | none => false

def carries (value v : String) : Bool := !value.isEmpty && mentions value v

def substitute (p value v : String) : String :=
  match basicPayload v with
  | some d =>
    if contains d p then String.ofList (v.toList.take 6) ++ b64Encode (replaceAll d p value)
    else replaceAll v p value
  | none => replaceAll v p value

def lookup (rules : Rules) (name : String) : Option Binding :=
  rules.names.find? (·.name == name)

def kindOf (rules : Rules) (b : Binding) : Option Kind :=
  match b.inline with
  | some k => some k
  | none => rules.kinds.find? (·.name == b.kind)

def allowedHeaders (k : Kind) : List String :=
  (k.headers.getD ["authorization"]).map lowerAscii

def hostBound (hosts : List String) (host : String) : Bool :=
  let pats := hosts.map lowerAscii
  let rec go : List Char → Bool
    | [] => false
    | '.' :: rest => pats.contains ("*." ++ String.ofList rest) || go rest
    | _ :: rest => go rest
  let h := lowerAscii host
  pats.contains h || go h.toList

def prefixOK (pre path : String) : Bool :=
  let p := pre.toList
  let s := path.toList
  p.isPrefixOf s && (s.length == p.length || p.getLast? == some '/' || (s.drop p.length).head? == some '/')

def routeValid (a : Allow) : Bool :=
  let pathPrefix := a.pathPrefix.getD ""
  let exact := a.pathExact.getD ""
  pathPrefix.isEmpty != exact.isEmpty && (!exact.isEmpty || a.queryExact.isNone)

def routesValid (rows : Option (List Allow)) : Bool :=
  (rows.getD []).all routeValid

def rowOK (a : Allow) (r : Request) : Bool :=
  let h := a.host.getD ""
  let exact := a.pathExact.getD ""
  a.method == r.method && (h.isEmpty || lowerAscii h == r.connectHost) && routeValid a &&
    (if exact.isEmpty then prefixOK (a.pathPrefix.getD "") r.path
     else exact == r.path && (a.queryExact.isNone || a.queryExact == some r.query))

def allowOK : Option (List Allow) → Request → Bool
  | none, _ => true
  | some l, r => l.any fun a => rowOK a r

def methodOverrideHeaders : List String :=
  ["x-http-method-override", "x-http-method", "x-method-override"]

def hasMethodOverride (r : Request) : Bool :=
  r.headers.any fun h => methodOverrideHeaders.contains (lowerAscii h.1)

def hexVal (c : Nat) : Option Nat :=
  if 48 ≤ c ∧ c ≤ 57 then some (c - 48)
  else if 97 ≤ c ∧ c ≤ 102 then some (c - 87)
  else if 65 ≤ c ∧ c ≤ 70 then some (c - 55)
  else none

def queryUnescape : List Nat → Option (List Nat)
  | [] => some []
  | 37 :: a :: b :: rest => do
    let x ← hexVal a
    let y ← hexVal b
    let tail ← queryUnescape rest
    pure ((x * 16 + y) :: tail)
  | 37 :: _ => none
  | 43 :: rest => (32 :: ·) <$> queryUnescape rest
  | c :: rest => (c :: ·) <$> queryUnescape rest

def parameterName (bs : List Nat) : List Nat :=
  ((bs.takeWhile (· != 0)).dropWhile (· == 32)).map fun c =>
    if c == 46 || c == 32 || c == 91 then 95
    else if 65 ≤ c && c ≤ 90 then c + 32 else c

def methodOverrideParameter : List Nat := "_method".toUTF8.toList.map (·.toNat)

def hasMethodOverrideParameter (query : String) : Bool :=
  ((query.map fun c => if c == ';' then '&' else c).splitOn "&").any fun part =>
    match queryUnescape ((String.ofList (part.toList.takeWhile (· != '='))).toUTF8.toList.map (·.toNat)) with
    | none => true
    | some name => parameterName name == methodOverrideParameter

def hasDotSegment (path : String) : Bool :=
  (path.splitOn "/").any fun s => s == "." || s == ".."

def hasEmptySegment (path : String) : Bool := contains path "//"

def hasEncodedSlash (rawPath : String) : Bool := contains (lowerAscii rawPath) "%2f"

def hasBackslash (rawPath : String) : Bool :=
  contains rawPath "\\" || contains (lowerAscii rawPath) "%5c"

def hasDotSegmentParameter (path : String) : Bool :=
  (path.splitOn "/").any fun s =>
    let before := String.ofList (s.toList.takeWhile (· != ';'))
    before == "." || before == ".."

def hasDoubleEncoding (path : String) : Bool :=
  let folded := lowerAscii path
  contains folded "%2f" || contains folded "%2e" || contains folded "%5c" || contains folded "%25"

def namesUnique : List String → Bool
  | [] => true
  | n :: ns => !ns.contains n && namesUnique ns

def kindNameOK (n : String) : Bool := !n.isEmpty && n.toList.all Char.isLower

def hostCharOK (c : Char) : Bool :=
  ('a' ≤ c && c ≤ 'z') || ('A' ≤ c && c ≤ 'Z') || ('0' ≤ c && c ≤ '9') || c == '-'

def labelOK : List Char → Bool
  | [] => false
  | c :: cs => c != '-' && (c :: cs).getLast? != some '-' && (c :: cs).all hostCharOK

def splitDots : List Char → List (List Char)
  | [] => [[]]
  | '.' :: rest => [] :: splitDots rest
  | c :: rest =>
    match splitDots rest with
    | [] => [[c]]
    | l :: ls => (c :: l) :: ls

def hostShapeOK (h : String) : Bool :=
  let cs := h.toList
  let name := if cs.take 2 == ['*', '.'] then cs.drop 2 else cs
  let labels := splitDots name
  !name.isEmpty && labels.all labelOK && !(labels.getLast?.getD []).all Char.isDigit

def hostsOK (hosts : List String) : Bool := !hosts.isEmpty && hosts.all hostShapeOK

def validate (rules : Rules) : Bool :=
  let declared := rules.kinds.map (·.name)
  namesUnique declared &&
  rules.kinds.all (fun k => kindNameOK k.name && hostsOK k.hosts && routesValid k.allow) &&
  namesUnique (rules.names.map (·.name)) &&
  rules.names.all fun b =>
    routesValid b.allow &&
      (match b.inline with
       | some k => b.kind.isEmpty && hostsOK k.hosts && routesValid k.allow
       | none => declared.contains b.kind)

def listed (k : Kind) (b : Binding) : Bool := k.allow.isSome || b.allow.isSome

def check (rules : Rules) (g : Grant) (value : String) (r : Request) :
    Except String (Binding × Kind) :=
  if g.placeholder.isEmpty then .error "empty placeholder" else
  match lookup rules g.secret with
  | none => .error "unknown secret"
  | some b =>
    match kindOf rules b with
    | none => .error "secret not behind airlock"
    | some k =>
      if k.hosts.isEmpty then .error "secret not behind airlock"
      else if !hostBound k.hosts r.connectHost then .error "host not bound"
      else if r.connectPort != 443 then .error "connect port is not 443"
      else if r.sni != r.connectHost then .error "sni mismatch"
      else if r.hostHeader != r.connectHost then .error "host header mismatch"
      else if hasDotSegment r.path then .error "path has a dot segment"
      else if listed k b && hasEmptySegment r.path then .error "path has an empty segment"
      else if listed k b && hasEncodedSlash r.rawPath then .error "path has an encoded slash"
      else if listed k b && hasBackslash r.rawPath then .error "path has a backslash"
      else if listed k b && hasDotSegmentParameter r.path then
        .error "path has a parameter on a dot segment"
      else if listed k b && hasDoubleEncoding r.path then
        .error "path has a double-encoded character"
      else if !allowOK k.allow r then .error "not allowed by rule"
      else if !allowOK b.allow r then .error "not allowed by the profile's rule"
      else if listed k b && hasMethodOverride r then
        .error "request carries a method override header"
      else if listed k b && hasMethodOverrideParameter r.query then
        .error "request carries a method override parameter"
      else if r.headers.any (fun h => carries value h.2) then
        .error "request already carries the value"
      else .ok (b, k)

def decideReq (rules : Rules) (g : Grant) (value : String) (r : Request) : Decision :=
  match check rules g value r with
  | .ok _ => .allow
  | .error e => .refuse e

def cipherRepositoryHeader : String := "cipher-repository"

def keepHeader (h : String × String) : Bool := lowerAscii h.1 != cipherRepositoryHeader

def swapHeader (allowed : List String) (p value : String) (h : String × String) : String × String :=
  if allowed.contains (lowerAscii h.1) then (h.1, substitute p value h.2) else h

def rewriteReq (rules : Rules) (g : Grant) (value : String) (r : Request) : Option Request :=
  match check rules g value r with
  | .ok bk =>
    some { r with headers := (r.headers.filter keepHeader).map (swapHeader (allowedHeaders bk.2) g.placeholder value) }
  | .error _ => none

end Airlock
