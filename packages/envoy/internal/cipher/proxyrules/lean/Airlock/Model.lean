import Airlock.GoText
import Airlock.Duration

/-!
# Airlock core model

The rules are the profiles file's kinds and one binding for each name the broker serves
behind the proxy. A binding names the kind its secret's `proxy` tag names (or holds the
inline rule of a transitional `dpop` proxy block), and may carry its profile's own `allow`.

The broker swaps placeholder `P` of grant `G` (for the name `S`) with `S`'s real value,
only in the request headers `S`'s kind names, only on a CONNECT host that kind binds, only
when the TLS name and the Host header equal that host, and only when both the kind's `allow`
and the binding's own `allow` allow the request, so a profile narrows its kind and never
widens it. The query and the body are never touched, and every `Cipher-Repository` header
is removed. When the policy loads, `checkKind` holds each kind to its rules and `covers`
holds each profile's rows to its kind's `allow`.

Strings represent Go bytes by one code point per byte. Basic credentials are decoded in the
model itself (base64, Go `StdEncoding` semantics: CR/LF ignored, padding required, non-zero
trailing bits accepted); the decoded payload must be valid UTF-8 to count as a Basic credential.

This file is the copy of `packages/envoy/internal/cipher/proxyrules/airlock.go`: every
function of that file has a definition here, named in `../README.md`, and the comparison
tests drive the two against each other through `Airlock/Link.lean`. A Go slice is an
`Option (List _)` wherever a function's answer tells a nil slice from an empty one, so the
two sides answer the same value, nil included. A change on one side is a change on the other.
-/
namespace Airlock

/-! ## Data -/

/-- One method and one decoded path prefix, or one exact decoded path, a credential may travel
on. A row names exactly one of `pathPrefix` and `pathExact`, and may name `queryExact`, the
exact raw query, only beside `pathExact`; Go's `Validate` and `CheckRow` refuse a row that does
not, and no request matches one. `pathPrefix` and `pathExact` are Go strings, the empty string
for a field the JSON leaves out. `queryExact` is an `Option` because Go's `ExactQuery` tells an
unset query, which leaves the query free, from a set empty one, which requires no query. A kind's
row holds no host; a profile's row may hold one of its kind's hosts, and then allows the request
on that host alone. `host` is an `Option` because Go writes the field `omitempty`: `none` and
`some ""` are both Go's empty host. -/
structure Allow where
  method : String
  pathPrefix : String := ""
  pathExact : String := ""
  queryExact : Option String := none
  host : Option String := none
  operation : String := ""
  deriving Repr, BEq

/-- One kind of the profiles file, every field of Go's `Kind`: the hosts it binds, the headers
its credential goes into, the shell variables it names, the ways it may go into a call, its
`allow`, its placeholder prefix and its longest grant. The decision reads the hosts, the headers
and the `allow`; `checkKind` reads the ways, the variables, the `allow` and `maxGrant`; and the
functions that answer a kind (`rulesKind`, `kindOf`) answer all of it. A slice is `none` where Go
holds nil. -/
structure Kind where
  name : String
  hosts : Option (List String) := none
  /-- `none` means the default `["authorization"]`. Compared ASCII-case-insensitively. -/
  headers : Option (List String) := none
  variables : Option (List String) := none
  ways : Option (List String) := none
  /-- `none`: any method and path. `some []`: nothing allowed. -/
  allow : Option (List Allow) := none
  placeholderPrefix : String := ""
  maxGrant : String := ""
  deriving Repr

/-- The kind's hosts as Go ranges over them: a nil list is an empty one. -/
def Kind.hostList (k : Kind) : List String := k.hosts.getD []

/-- One name behind the proxy: the kind it is decided under, or an inline rule (a binding
names one or holds the other, never both), and its profile's own `allow`, `none` when the
profile has none. `way` is the way its secret's type takes into a call, no part of the
decision. The inline rule is a transitional `dpop` proxy block's; it goes when a kind with the
`dpop` way replaces the profiles file's `dpop` blocks. -/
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
  /-- The port the CONNECT named. Only 443 may carry a value: the three names the decision
  compares carry no port, so 443 is the only port the rules speak about, and another port of
  one name is another service. -/
  connectPort : Nat
  sni : String
  hostHeader : String
  method : String
  path : String
  /-- The path as the command sent it, percent-encoding kept: the one form that tells an
  encoded `/` or `\` from a `/`. -/
  rawPath : String
  headers : List (String × String)
  query : String
  body : String
  deriving Repr

inductive Decision where
  | allow
  | refuse (reason : String)
  deriving Repr, BEq

/-! ## String helpers (on `List Char`, so they are total and plain to reason about) -/

/-- ASCII-only lower-casing (`Char.toLower` touches only `A`–`Z`). Its Go function is
`fold.ASCII` (`packages/envoy/internal/fold`), which `airlock.go` and the proxy port share. -/
def lowerAscii (s : String) : String := s.map Char.toLower

/-- `pat` occurs in `s` as a contiguous run. -/
def containsL : List Char → List Char → Bool
  | [], pat => pat.isEmpty
  | c :: cs, pat => pat.isPrefixOf (c :: cs) || containsL cs pat

def contains (s pat : String) : Bool := containsL s.toList pat.toList

/-- Replace each leftmost, non-overlapping occurrence of a non-empty `pat` by `rep`.
`fuel` ≥ length of the input suffices: every step consumes at least one char. -/
def replaceL (pat rep : List Char) : Nat → List Char → List Char
  | 0, s => s
  | _ + 1, [] => []
  | n + 1, c :: cs =>
    if !pat.isEmpty && pat.isPrefixOf (c :: cs) then
      rep ++ replaceL pat rep n ((c :: cs).drop pat.length)
    else c :: replaceL pat rep n cs

/-- Go's `strings.ReplaceAll`: each leftmost, non-overlapping occurrence of `pat` replaced by
`rep`. An empty `pat` matches at the start and after each character, as the Go's matches at the
start and after each UTF-8 sequence, so a string of `k` characters takes `k + 1` copies of
`rep`. `Rewrite` never swaps an empty placeholder (`admit` refuses it first), but `SwapForScan`
takes any. -/
def replaceAll (s pat rep : String) : String :=
  if pat.isEmpty then
    rep ++ String.join ((CipherBytes.utf8Segments s).map fun (_, bytes) => bytes ++ rep)
  else String.ofList (replaceL pat.toList rep.toList s.length s.toList)

/-- Trim HTTP optional whitespace (SP, HTAB) at both ends. -/
def trimOWS (cs : List Char) : List Char :=
  let ows : Char → Bool := fun c => c == ' ' || c == '\t'
  ((cs.dropWhile ows).reverse.dropWhile ows).reverse

/-! ## Base64 (standard alphabet, padded) -/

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

def b64Encode (s : String) : String := String.ofList (encodeL (CipherBytes.toBytes s).toList)

/-! ## Basic credentials -/

/-- If `v` is `Basic <base64>` (scheme case-insensitive) whose payload decodes to valid
UTF-8, the decoded `user:pass`. -/
def basicPayload (v : String) : Option String :=
  let cs := v.toList
  if cs.length > 6 && lowerAscii (String.ofList (cs.take 6)) == "basic " then
    match b64Decode (trimOWS (cs.drop 6)) with
    | some bytes =>
      if (String.fromUTF8? (ByteArray.mk bytes.toArray)).isSome then
        some (CipherBytes.fromBytes bytes)
      else none
    | none => none
  else none

/-- `value` appears in a header value, directly or inside a Basic credential. -/
def mentions (value v : String) : Bool :=
  contains v value || match basicPayload v with
    | some d => contains d value
    | none => false

/-- The request already carries the real value in a header, directly or inside a decoded
Basic credential. The empty value carries nowhere: every string contains it. -/
def carries (value v : String) : Bool := !value.isEmpty && mentions value v

/-- Swap placeholder `p` with `value` in one header value. Inside a Basic credential the
placeholder may be the user or the password; the credential is re-encoded. -/
def substitute (p value v : String) : String :=
  match basicPayload v with
  | some d =>
    if contains d p then String.ofList (v.toList.take 6) ++ b64Encode (replaceAll d p value)
    else replaceAll v p value
  | none => replaceAll v p value

/-! ## Rules -/

/-- A name's binding: the first binding of that name, as Go's `Rules.Lookup` finds it. -/
def lookup (rules : Rules) (name : String) : Option Binding :=
  rules.names.find? (·.name == name)

/-- Go's `Rules.Kind`: the first kind of that name. -/
def rulesKind (rules : Rules) (name : String) : Option Kind :=
  rules.kinds.find? (·.name == name)

/-- The kind a binding is decided under: its inline rule, or the first kind of the name it
names, as Go's `Rules.KindOf` answers for a binding; `none` for a kind the rules do not
declare, which a valid file never holds. -/
def kindOf (rules : Rules) (b : Binding) : Option Kind :=
  match b.inline with
  | some k => some k
  | none => rulesKind rules b.kind

/-- Go's `Rules.KindOf` itself, whose binding is a pointer: `none` for a nil one. -/
def kindOfRef (rules : Rules) : Option Binding → Option Kind
  | none => none
  | some b => kindOf rules b

/-- Go's `Rules.HostsOf`: the hosts of the kind a name is decided under, as that kind holds
them (a nil list included), and `none` for a name of no binding or no kind. -/
def hostsOf (rules : Rules) (name : String) : Option (List String) :=
  match kindOfRef rules (lookup rules name) with
  | some k => k.hosts
  | none => none

/-- Go's `Kind.HeaderNames`: the kind's own header list, an empty one included, or
`["authorization"]` when it names none. -/
def headerNames (k : Kind) : List String := k.headers.getD ["authorization"]

/-- The headers a credential of the kind goes into, ASCII-lower-cased, as `swap` compares a
request header's name with each of `headerNames`. -/
def allowedHeaders (k : Kind) : List String := (headerNames k).map lowerAscii

def canonicalWords (words : List String) (folded : Bool) : List String :=
  let words := if folded then words.map lowerAscii else words
  (words.mergeSort (fun a b => compare a b != .gt)).eraseDups

/-- The order Go's `CompareExactRoutes` gives two exact queries: an unset query before a set
one, and two set ones by their bytes. Two unset ones are equal, as Go's compares their two empty
raw strings. -/
def compareQuery : Option String → Option String → Ordering
  | none, none => .eq
  | none, some _ => .lt
  | some _, none => .gt
  | some a, some b => compare a b

/-- Go's `CompareExactRoutes`: two rows by their exact paths, then by their exact queries. -/
def compareExactRoutes (a b : Allow) : Ordering :=
  (compare a.pathExact b.pathExact).then (compareQuery a.queryExact b.queryExact)

/-- The comparison `Kind.CanonicalScope` sorts a kind's rows by: method, path prefix, host and
exact route, and then, for two exact rows equal on all of those, the operation. Two prefix rows
that differ only in their operation compare equal, as in the Go. -/
def compareRow (a b : Allow) : Ordering :=
  let order := (compare a.method b.method).then
    ((compare a.pathPrefix b.pathPrefix).then
      ((compare (a.host.getD "") (b.host.getD "")).then (compareExactRoutes a b)))
  if order != .eq || a.pathExact.isEmpty then order else compare a.operation b.operation

/-- Go's `slices.Compact` on rows: each run of equal neighbours kept once. -/
def compactRows : List Allow → List Allow
  | a :: b :: rest => if a == b then compactRows (b :: rest) else a :: compactRows (b :: rest)
  | rows => rows

/-- Go's `Kind.CanonicalScope`. The rows are sorted by `compareRow` with a stable sort and then
compacted. Go's `slices.SortFunc` sorts 12 rows or fewer by insertion, which is stable, so the
two agree on such lists even where `compareRow` calls two different rows equal. -/
def canonicalScope (k : Kind) : Kind :=
  { k with
    hosts := some (canonicalWords k.hostList true)
    headers := some (canonicalWords (headerNames k) true)
    variables := some (canonicalWords (k.variables.getD []) false)
    ways := some (canonicalWords (k.ways.getD []) false)
    allow := k.allow.map (fun rows =>
      let rows := rows.map fun r =>
        let host := lowerAscii (r.host.getD "")
        { r with host := if host.isEmpty then none else some host }
      compactRows (rows.mergeSort (fun a b => compareRow a b != .gt)))
    maxGrant := ((parseDuration k.maxGrant).map durationString).getD k.maxGrant }

/-- Exact names, or `*.suffix` patterns matching one or more labels before `suffix`.
Both sides are compared ASCII-lower-cased. -/
def hostBound (hosts : List String) (host : String) : Bool :=
  let pats := hosts.map lowerAscii
  let rec go : List Char → Bool
    | [] => false
    | '.' :: rest => pats.contains ("*." ++ String.ofList rest) || go rest
    | _ :: rest => go rest
  let h := lowerAscii host
  pats.contains h || go h.toList

/-- A path prefix holds a path when the path is the prefix, or continues it at a `/`
boundary: a prefix that ends with `/`, or a path whose next character is `/`. So
`"/storage-limit"` holds `"/storage-limit"` and `"/storage-limit/7"` and not
`"/storage-limitX"`. Read on characters where Go reads bytes; for valid UTF-8 the two
agree, since a prefix of characters is a prefix of bytes ending at a character's end and `/`
is one byte. -/
def prefixOK (pre path : String) : Bool :=
  let p := pre.toList
  let s := path.toList
  p.isPrefixOf s && (s.length == p.length || p.getLast? == some '/' || (s.drop p.length).head? == some '/')

/-- Go's `Allow.path`: the row's exact path, or its prefix when it names no exact path. -/
def allowPath (a : Allow) : String := if a.pathExact.isEmpty then a.pathPrefix else a.pathExact

/-- Go's `Allow.routeError`: why the row's route fields name no route, or `""` when they name
one: exactly one of `pathPrefix` and `pathExact` is not empty, and `queryExact` is set only
beside `pathExact`. -/
def routeError (a : Allow) : String :=
  if a.pathPrefix.isEmpty == a.pathExact.isEmpty then
    "must name exactly one nonempty pathPrefix (path prefix) or pathExact"
  else if a.queryExact.isSome && a.pathExact.isEmpty then "can set queryExact only with pathExact"
  else ""

/-- A row whose route fields name a route. -/
def routeValid (a : Allow) : Bool := (routeError a).isEmpty

/-- Every row of a list names a route; a nil list holds no row. -/
def routesValid (rows : Option (List Allow)) : Bool :=
  (rows.getD []).all routeValid

/-- Go's `checkRoutes`: the first row, counted from index `i`, whose route fields name no route,
named by its index, or `none`. -/
def checkRoutes : Nat → List Allow → Option String
  | _, [] => none
  | i, a :: rest =>
    if (routeError a).isEmpty then checkRoutes (i + 1) rest else some s!"allow[{i}] {routeError a}"

/-- Go's `Allow.matches`: one row allows a request of its method, on the row's host when it names
one, the host compared ASCII-lower-cased, when its route fields name a route and the route holds
the request: a prefix row holds a path its prefix holds, and an exact row holds its exact path,
with its exact raw query when it sets one. -/
def rowOK (a : Allow) (r : Request) : Bool :=
  let h := a.host.getD ""
  a.method == r.method && (h.isEmpty || lowerAscii h == r.connectHost) && routeValid a &&
    (if a.pathExact.isEmpty then prefixOK a.pathPrefix r.path
     else a.pathExact == r.path && (a.queryExact.isNone || a.queryExact == some r.query))

/-- `none` allows any method and path; a list allows what one of its rows allows, so `some []`
allows nothing. -/
def allowOK : Option (List Allow) → Request → Bool
  | none, _ => true
  | some l, r => l.any fun a => rowOK a r

def listOperation (r : Request) : List Allow → String → String
  | [], operation => operation
  | a :: rest, operation =>
    if rowOK a r then
      if a.operation.isEmpty then "" else listOperation r rest a.operation
    else listOperation r rest operation

def operationFor (rules : Rules) (g : Grant) (r : Request) : String :=
  match lookup rules g.secret with
  | none => ""
  | some b =>
    let k := (kindOf rules b).map (fun k => listOperation r (k.allow.getD []) "")
    match k with
    | some op => if op.isEmpty then listOperation r (b.allow.getD []) "" else op
    | none => listOperation r (b.allow.getD []) ""

/-- Go's `AllowHosts`: the hosts an `allow` narrows its kind's to, and whether it narrows them.
A missing `allow`, or one that holds a row of no host, does not narrow (`none`, false); otherwise
each host its rows name, once and in the order they first name it, ASCII-lower-cased, and true,
so a present empty `allow` answers an empty list that is not nil. -/
def allowHosts : Option (List Allow) → Option (List String) × Bool
  | none => (none, false)
  | some rows => go rows []
where
  go : List Allow → List String → Option (List String) × Bool
    | [], hosts => (some hosts, true)
    | row :: rest, hosts =>
      let h := row.host.getD ""
      if h.isEmpty then (none, false)
      else
        let host := lowerAscii h
        go rest (if hosts.contains host then hosts else hosts ++ [host])

def legionFullSuiteStatusPrefix : String := "/repos/cybermonklabs/legion/statuses/"

/-- Go's `CheckRow`: the first rule one row breaks, or `none`. Its route fields name a route,
and a row that names an operation names one the proxy knows, on the method and endpoint that
operation takes. -/
def checkRow (a : Allow) : Option String :=
  if !(routeError a).isEmpty then some s!"allow row {routeError a}"
  else if a.operation.isEmpty then none
  else if a.operation == "legion-full-suite-status" then
    if a.method == "POST" && a.pathPrefix == legionFullSuiteStatusPrefix then none
    else some s!"allow row {a.method} {allowPath a} names {a.operation}, which requires POST {legionFullSuiteStatusPrefix}"
  else if a.operation == "query" then
    if a.method == "POST" then none
    else some s!"allow row {a.method} {allowPath a} names the operation {a.operation}, which a GraphQL request carries on a POST alone"
  else some s!"allow row {a.method} {allowPath a} names the unknown operation {goQuote a.operation}"

/-- Go's `Allow.coversRoute`: the route of `o` holds every path and query the route of `row`
holds. An exact row holds the same exact path, with any query when it sets none and the same
query when it sets one; a prefix row holds the row's path, exact or prefix, at a `/` boundary. -/
def coversRoute (o row : Allow) : Bool :=
  if o.pathExact.isEmpty then prefixOK o.pathPrefix (allowPath row)
  else o.pathExact == row.pathExact && (o.queryExact.isNone || o.queryExact == row.queryExact)

/-- Go's `Covers`, the conservative cover rule. A row `CheckRow` refuses is covered by nothing. A
missing `old` covers every other row; otherwise a row of `old` that `CheckRow` takes covers `row`
when it has the same method, names no host or `row`'s host, the two compared ASCII-lower-cased,
names no operation or `row`'s, and its route holds `row`'s (`coversRoute`). -/
def covers (old : Option (List Allow)) (row : Allow) : Bool :=
  (checkRow row).isNone && match old with
  | none => true
  | some os => os.any fun o =>
    let oh := o.host.getD ""
    (checkRow o).isNone && o.method == row.method &&
      (oh.isEmpty || lowerAscii oh == lowerAscii (row.host.getD "")) &&
      (o.operation.isEmpty || o.operation == row.operation) && coversRoute o row

/-- Go's `Outside`: the rows `old` does not cover, in order, and `none` (a nil slice) when it
covers every one. -/
def outside (old : Option (List Allow)) : List Allow → Option (List Allow)
  | [] => none
  | row :: rest =>
    let tail := outside old rest
    if covers old row then tail else some (row :: tail.getD [])

/-- The header names a service may read the request's method from instead of the method on
the request line: `X-HTTP-Method-Override` is the one Google's APIs honour, and
`X-HTTP-Method` and `X-Method-Override` are the two other spellings in the wild. They are
held ASCII-lower-cased, which is how every header name here is compared. -/
def methodOverrideHeaders : List String :=
  ["x-http-method-override", "x-http-method", "x-method-override"]

/-- The request carries one of those headers, whatever its value: the value is the service's
to read, so the airlock refuses the header rather than deciding which methods one of them
could have named. -/
def hasMethodOverride (r : Request) : Bool :=
  r.headers.any fun h => methodOverrideHeaders.contains (lowerAscii h.1)

/-- The value of one hex digit, given as a byte: `0`-`9`, `a`-`f` and `A`-`F`, as Go's
`net/url` reads them. -/
def hexVal (c : Nat) : Option Nat :=
  if 48 ≤ c ∧ c ≤ 57 then some (c - 48)
  else if 97 ≤ c ∧ c ≤ 102 then some (c - 87)
  else if 65 ≤ c ∧ c ≤ 70 then some (c - 55)
  else none

/-- Go's `url.QueryUnescape`, on bytes: each `%` and the two hex digits after it is the byte they
name, each `+` is a space, and every other byte is itself; `none` when a `%` has no two hex
digits after it. -/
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

/-- A decoded parameter name as the services that honour `_method` read it: cut at its first NUL
byte, as PHP and Symfony cut a decoded name; its leading spaces dropped; each `.`, space and `[`
read as `_` (PHP reads `.` and a space so, and drops a name that opens with `[`, so reading `[`
as `_` only refuses more); then ASCII-lower-cased, as every name here is compared. -/
def parameterName (bs : List Nat) : List Nat :=
  ((bs.takeWhile (· != 0)).dropWhile (· == 32)).map fun c =>
    if c == 46 || c == 32 || c == 91 then 95
    else if 65 ≤ c && c ≤ 90 then c + 32 else c

/-- `_method`, the query parameter name Laravel, Symfony and Express's method-override middleware
read the request's method from, as bytes. -/
def methodOverrideParameter : List Nat := "_method".toUTF8.toList.map (·.toNat)

/-- The query, as the command sent it, holds a parameter a service reads as `_method`, whatever
its value or none: the query split on `"&"` and on `";"` (each `;` read as `&`, then split on
`"&"`), a part's name its text before its first `"="`, or the whole part when it has none,
decoded (`queryUnescape`) and read as `parameterName` reads it. A name that does not decode
counts as one. `String.splitOn "&"` answers as Go's `strings.Split` does, for the reason
`hasDotSegment` gives. -/
def hasMethodOverrideParameter (query : String) : Bool :=
  ((query.map fun c => if c == ';' then '&' else c).splitOn "&").any fun part =>
    match queryUnescape ((part.toList.takeWhile (· != '=')).map Char.toNat) with
    | none => true
    | some name => parameterName name == methodOverrideParameter

/-- The path holds a segment that is `.` or `..`: the path split on `"/"`, each segment
compared whole, so `"/v1/../admin"` and `"/a/./b"` hold one while `"/v1/..foo"` and
`"/v1/.../x"` hold none.

`String.splitOn "/"` and Go's `strings.Split(path, "/")` answer alike on every input - the
empty path is one empty segment on both sides, and a leading or trailing slash is an empty
segment at that end on both - so the two sides refuse the same paths. -/
def hasDotSegment (path : String) : Bool :=
  (path.splitOn "/").any fun s => s == "." || s == ".."

/-- The path holds an empty segment: two slashes in a row. A reader that merges them reads
`"/a//b"` as `"/a/b"` and one that does not reads another route, so under an `allow` list the
airlock carries neither. A trailing slash is no empty segment here. -/
def hasEmptySegment (path : String) : Bool := contains path "//"

/-- The path as the command sent it holds a percent-encoded `/`, `%2F` or `%2f`: the decoded
path reads it as a separator and a service may read it as a byte of one segment. -/
def hasEncodedSlash (rawPath : String) : Bool := contains (lowerAscii rawPath) "%2f"

/-- The path as the command sent it holds a `\`, literal or percent-encoded (`%5C` or `%5c`): a
reader that takes `\` for `/` reads another path than the literal one an `allow` prefix holds. -/
def hasBackslash (rawPath : String) : Bool :=
  contains rawPath "\\" || contains (lowerAscii rawPath) "%5c"

/-- The path holds a segment whose text before its first `;` is `.` or `..`: a reader that cuts a
`;` parameter off a segment before it resolves dot segments (Tomcat, Jetty and Spring do) reads
`"/v1/..;/admin"` as `"/admin"`. It reads the decoded path, which holds a `;` for `%3B` and a
`.` for `%2E`. -/
def hasDotSegmentParameter (path : String) : Bool :=
  (path.splitOn "/").any fun s =>
    let before := String.ofList (s.toList.takeWhile (· != ';'))
    before == "." || before == ".."

/-- The decoded path holds `%2F`, `%2E`, `%5C` or `%25`, in either case: a `%` reaches the decoded
path only from a `%25` the command sent, so a server that decodes twice reads a `/`, a `.` or a
`\` there, and one that decodes three times or more reads one behind a `%25`. -/
def hasDoubleEncoding (path : String) : Bool :=
  let folded := lowerAscii path
  contains folded "%2f" || contains folded "%2e" || contains folded "%5c" || contains folded "%25"

def pathUnder (pre : String) (r : Request) : Bool :=
  prefixOK pre r.path && !hasDotSegment r.path && !hasEmptySegment r.path &&
    !hasEncodedSlash r.rawPath && !hasBackslash r.rawPath &&
    !hasDotSegmentParameter r.path && !hasDoubleEncoding r.path &&
    !hasMethodOverride r && !hasMethodOverrideParameter r.query

def namesUnique : List String → Bool
  | [] => true
  | n :: ns => !ns.contains n && namesUnique ns

/-- A kind's name is one lowercase word: `a`-`z` alone, never empty. -/
def kindNameOK (n : String) : Bool := !n.isEmpty && n.toList.all Char.isLower

/-- A character a host label may hold: a letter, a digit or a hyphen. -/
def hostCharOK (c : Char) : Bool :=
  ('a' ≤ c && c ≤ 'z') || ('A' ≤ c && c ≤ 'Z') || ('0' ≤ c && c ≤ '9') || c == '-'

/-- A label of a host: never empty, never starting or ending with a hyphen, and every
character one `hostCharOK` takes. -/
def labelOK : List Char → Bool
  | [] => false
  | c :: cs => c != '-' && (c :: cs).getLast? != some '-' && (c :: cs).all hostCharOK

/-- The labels of a host, splitting on `'.'`: an empty host has one empty label, and a
leading, doubled or trailing dot leaves an empty label, which `labelOK` refuses. -/
def splitDots : List Char → List (List Char)
  | [] => [[]]
  | '.' :: rest => [] :: splitDots rest
  | c :: rest =>
    match splitDots rest with
    | [] => [[c]]
    | l :: ls => (c :: l) :: ls

/-- A host the airlock can bind a request to: a host name `hostBound` holds exactly, or
`"*."` and one, a suffix it looks up. Every label passes `labelOK`, and the last is not all
digits. A host written with a scheme, a path, a port, or `"*"` without the `"*."` that
`hostBound` looks up, matches no request ever and binds the secret nowhere. An IPv4 address
matches the CONNECT host of a request to it, but `check` refuses every such request
`"sni mismatch"`, because a TLS client names no address in its SNI (RFC 6066 section 3). A
host name is told from a dotted-decimal address by its last label, which in a host name is
never all digits (RFC 1123 section 2.1), and that is the test here. The characters are read
as a list, as `hostBound` reads them, so the two cannot drift. -/
def hostShapeOK (h : String) : Bool :=
  let cs := h.toList
  let name := if cs.take 2 == ['*', '.'] then cs.drop 2 else cs
  let labels := splitDots name
  !name.isEmpty && labels.all labelOK && !(labels.getLast?.getD []).all Char.isDigit

/-- One kind's hosts, or one inline rule's: at least one, each one `hostShapeOK` takes. -/
def hostsOK (hosts : List String) : Bool := !hosts.isEmpty && hosts.all hostShapeOK

/-- Rules validation as one Boolean: the kinds' names are distinct, each one lowercase word, and
each kind names a host and only hosts the airlock can bind; the bindings' names are distinct, and
a binding holds an inline rule and names no kind, its rule naming a host and only hosts the
airlock can bind, or names a kind the rules declare; and every row of a kind's, a binding's or an
inline rule's `allow` names a route (`routeValid`). It is no copy of a Go function: it restates
when `validateError`, the copy of Go's `Validate`, answers nothing, and `validate_iff` proves the
two agree on every input. A kind of no host would hold every value of the kind back and carry it
nowhere, so it is refused here (theorem `T4`); `check` still refuses every request for one
("secret not behind airlock"), since a decision does not assume a validated file. -/
def validate (rules : Rules) : Bool :=
  let declared := rules.kinds.map (·.name)
  namesUnique declared &&
  rules.kinds.all (fun k => kindNameOK k.name && hostsOK k.hostList && routesValid k.allow) &&
  namesUnique (rules.names.map (·.name)) &&
  rules.names.all fun b =>
    routesValid b.allow &&
      (match b.inline with
       | some k => b.kind.isEmpty && hostsOK k.hostList && routesValid k.allow
       | none => declared.contains b.kind)

/-- Go's `hostsOK`: why one kind's hosts, or one inline rule's, fail `Validate`'s rule, named
`at_`, or `none`: no host at all, or the first host `hostShapeOK` refuses. -/
def hostsOKError (at_ : String) (hosts : List String) : Option String :=
  if hosts.isEmpty then some s!"{at_}: names no host"
  else match hosts.find? (!hostShapeOK ·) with
    | some h => some s!"{at_}: host {goQuote h} is not a DNS name or a {goQuote "*."} suffix, so the airlock binds the credential nowhere"
    | none => none

/-- The first loop of Go's `Validate`, over the kinds from index `i`: `seen` is the names of the
kinds before them (the Go's `kinds` map), and the answer is every kind's name, the declared names
the second loop reads, or the first refusal. -/
def validateKinds : Nat → List String → List Kind → Except String (List String)
  | _, seen, [] => .ok seen
  | i, seen, k :: ks =>
    let at_ := s!"kinds[{i}] {goQuote k.name}"
    if seen.contains k.name then .error s!"{at_}: the name is repeated"
    else if !kindNameOK k.name then .error s!"{at_}: the name is not one lowercase word"
    else match hostsOKError at_ k.hostList with
      | some e => .error e
      | none =>
        match checkRoutes 0 (k.allow.getD []) with
        | some e => .error s!"{at_}: {e}"
        | none => validateKinds (i + 1) (k.name :: seen) ks

/-- The second loop of Go's `Validate`, over the bindings from index `i`: `declared` is every
kind's name, `seen` the names of the bindings before them, and the answer is the first refusal or
`none`. -/
def validateNames (declared : List String) : Nat → List String → List Binding → Option String
  | _, _, [] => none
  | i, seen, b :: bs =>
    let at_ := s!"names[{i}] {goQuote b.name}"
    if seen.contains b.name then some s!"{at_}: the name is repeated"
    else if b.inline.isSome && b.kind != "" then
      some s!"{at_}: the binding names the kind {goQuote b.kind} and holds an inline rule"
    else if b.inline.isNone && !declared.contains b.kind then
      some s!"{at_}: the kind {goQuote b.kind} is no kind of the rules"
    else match checkRoutes 0 (b.allow.getD []) with
      | some e => some s!"{at_}: {e}"
      | none =>
        let rest := validateNames declared (i + 1) (b.name :: seen) bs
        match b.inline with
        | some k =>
          match hostsOKError at_ k.hostList with
          | some e => some e
          | none =>
            match checkRoutes 0 (k.allow.getD []) with
            | some e => some s!"{at_}: inline: {e}"
            | none => rest
        | none => rest

/-- Go's `Validate`: the text of the first refusal, or `none` where the Go answers nil. -/
def validateError (rules : Rules) : Option String :=
  match validateKinds 0 [] rules.kinds with
  | .error e => some e
  | .ok declared => validateNames declared 0 [] rules.names

/-- Go's `Ways`: every way a kind may list, in the order a refusal names them. -/
def ways : List String := ["swap", "mint", "sign", "exchange", "dpop"]

/-- Go's `shellName`: a shell variable name, `_` or an ASCII letter first and `_`, ASCII letters
and digits after it, never empty. -/
def shellName (v : String) : Bool :=
  match v.toList with
  | [] => false
  | c :: cs =>
    let letter (c : Char) : Bool := c == '_' || ('A' ≤ c && c ≤ 'Z') || ('a' ≤ c && c ≤ 'z')
    letter c && cs.all fun c => letter c || ('0' ≤ c && c ≤ '9')

/-- The ways loop of Go's `CheckKind`: the first way that is none of `ways`, or that `seen`
(the ways before it) already holds. -/
def checkWays : List String → List String → Option String
  | _, [] => none
  | seen, w :: ws =>
    if !ways.contains w then some s!"ways names {goQuote w}, which is not one of {", ".intercalate ways}"
    else if seen.contains w then some s!"ways names {goQuote w} twice"
    else checkWays (w :: seen) ws

def legionFullSuiteStatusPrefix : String := "/repos/cybermonklabs/legion/statuses/"

def checkRow (a : Allow) : Option String :=
  if a.operation.isEmpty then none
  else if a.operation == "legion-full-suite-status" then
    if a.method == "POST" && a.pathPrefix == legionFullSuiteStatusPrefix then none
    else some s!"allow row {a.method} {a.pathPrefix} names {a.operation}, which requires POST {legionFullSuiteStatusPrefix}"
  else if a.operation == "query" then
    if a.method == "POST" then none
    else some s!"allow row {a.method} {a.pathPrefix} names the operation {a.operation}, which a GraphQL request carries on a POST alone"
  else some s!"allow row {a.method} {a.pathPrefix} names the unknown operation {goQuote a.operation}"

def checkKindRow (a : Allow) : Option String :=
  if (a.host.getD "").isEmpty then checkRow a
  else some s!"allow row {a.method} {a.pathPrefix} names the host {goQuote (a.host.getD "")}: a kind's row binds every host of its kind, and only a profile's row names one"

/-- Go's `CheckKind`'s `max_grant` rule: a `max_grant` that `time.ParseDuration` refuses or reads
as less than a second. -/
def maxGrantBad (s : String) : Bool :=
  match parseDuration s with
  | some d => d < 1000000000
  | none => true

/-- Go's `CheckKind`: the text of the first rule the kind breaks, or `none` where the Go answers
nil. It lists at least one way, each of `ways` and none twice; no row of its `allow` names a
host; its `max_grant`, when it has one, is a Go duration of at least a second; and each of its
variables is a shell variable name. -/
def checkKind (k : Kind) : Option String :=
  let ws := k.ways.getD []
  if ws.isEmpty then
    some s!"ways names no way; a kind takes at least one of {", ".intercalate ways}"
  else match checkWays [] ws with
  | some e => some e
  | none =>
  match (k.allow.getD []).findSome? checkKindRow with
  | some e => some e
  | none =>
  if !k.maxGrant.isEmpty && maxGrantBad k.maxGrant then
    some s!"max_grant {goQuote k.maxGrant} is not a Go duration of at least a second"
  else match (k.variables.getD []).find? (!shellName ·) with
  | some v => some s!"variables names {goQuote v}, which is no shell variable name"
  | none => none

/-! ## Decision and rewrite -/

/-- The kind or the binding has an `allow` list: the rules that keep a list meaning what it
says are read under one. -/
def listed (k : Kind) (b : Binding) : Bool := k.allow.isSome || b.allow.isSome

/-- Go's `Admit`: every rule of the decision that reads no value. It answers the binding and the
kind the request may carry, or the reason it may not; Go's `Admit` answers the kind alone, and
the binding is the one `lookup` answers. The reasons and the order they are reported in are the
contract with Go's `Admit`.

The name's binding gives its kind, whose hosts and `allow` bind every secret of the kind,
and its profile's own `allow`, which narrows that one name: a request goes through only when
both allow it (theorem `no_widen`), so a profile never widens its kind.

The CONNECT port must be 443: every name the decision compares - the CONNECT host, the TLS
name and the Host header - carries no port, so 443 is the only port the rules speak about,
and another port of one name is another service. It is read above the two name comparisons
because the port is part of what the CONNECT named.

A path that holds a dot segment is refused for every kind: a reader that resolves it (RFC 3986
section 5.2.4) reads another path than the literal one. A path that holds an empty segment, a dot
segment with a `;` parameter or an escaped `/`, `.`, `\` or `%` left after one decoding, or a raw
path that holds a percent-encoded `/` or a `\` in any spelling, is refused when, and only when,
the kind or the profile has an `allow` list (`listed`): an `allow` prefix bounds the path the
service will read, and a reader that merges slashes, cuts `;` parameters before it resolves dot
segments, decodes `%2F`, takes `\` for `/` or decodes twice first reads another path than the
literal one the prefix holds. With neither list every path of the kind's hosts is allowed
already, so such a path escapes no prefix. The path rules are read directly above the `allow`
tests because they are what makes those rules mean what they say.

A request carrying a method override header, or a method override parameter in its query, is
refused when, and only when, the kind or the profile has an `allow` list. `allowOK` compares the
method on the request line, while a service that reads `X-HTTP-Method-Override` (Google's APIs
do), one of its two other spellings, or a `_method` parameter acts on the method that names, so
a list allowing `{POST, /prefix}` would carry the value on a PATCH or a DELETE under that
prefix. With neither list every method is allowed already, so they take nothing away and are
not refused. They are read directly below the `allow` tests. -/
def admit (rules : Rules) (g : Grant) (r : Request) : Except String (Binding × Kind) :=
  if g.placeholder.isEmpty then .error "empty placeholder" else
  match lookup rules g.secret with
  | none => .error "unknown secret"
  | some b =>
    match kindOf rules b with
    | none => .error "secret not behind airlock"
    | some k =>
      if k.hostList.isEmpty then .error "secret not behind airlock"
      else if !hostBound k.hostList r.connectHost then .error "host not bound"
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
      else .ok (b, k)

/-- The one decision both `decideReq` and `rewriteReq` take, as Go's `check`: `admit`, and then
the one rule that reads the value. That test reads **every** header of the request, not only the
ones the kind names, and no way is exempt: a request that already carries the real value learnt
it somewhere other than this swap, so the airlock refuses it. -/
def check (rules : Rules) (g : Grant) (value : String) (r : Request) :
    Except String (Binding × Kind) :=
  match admit rules g r with
  | .error e => .error e
  | .ok bk =>
    if r.headers.any (fun h => carries value h.2) then .error "request already carries the value"
    else .ok bk

/-- Go's `Decide`. -/
def decideReq (rules : Rules) (g : Grant) (value : String) (r : Request) : Decision :=
  match check rules g value r with
  | .ok _ => .allow
  | .error e => .refuse e

/-- The request header a command names a repository in, for the broker to mint a GitHub token
for that one repository. The proxy removes it from every request it reads, so no service ever
sees it. ASCII-lower-cased, as every header name here is compared. -/
def cipherRepositoryHeader : String := "cipher-repository"

/-- A header the rewrite keeps: every one but `Cipher-Repository`, in any case spelling. -/
def keepHeader (h : String × String) : Bool := lowerAscii h.1 != cipherRepositoryHeader

def swapHeader (allowed : List String) (p value : String) (h : String × String) : String × String :=
  if allowed.contains (lowerAscii h.1) then (h.1, substitute p value h.2) else h

/-- Go's `swap`: the placeholder swapped for the value in the headers the kind names, and every
`Cipher-Repository` header removed; the rest of the request as it came in. -/
def swap (k : Kind) (p value : String) (r : Request) : Request :=
  { r with headers := (r.headers.filter keepHeader).map (swapHeader (allowedHeaders k) p value) }

/-- Go's `Rewrite`: `check`, and then `swap`. -/
def rewriteReq (rules : Rules) (g : Grant) (value : String) (r : Request) : Option Request :=
  match check rules g value r with
  | .ok bk => some (swap bk.2 g.placeholder value r)
  | .error _ => none

/-- Go's `SwapForScan`: `swap` with a space for the value. Go's takes the kind by pointer and a
nil one panics; this takes a kind. -/
def swapForScan (k : Kind) (p : String) (r : Request) : Request := swap k p " " r

end Airlock
