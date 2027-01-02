import Airlock.Model
import LeanWire

/-!
# The airlock copy's side of the comparison

`airlock_serve` answers one line of the call protocol (`LeanWire.serve`): each call names one Go
function of `proxyrules` in `fn`, with its arguments as Go's `encoding/json` writes them, and its
answer is that function's result as `encoding/json` writes the Go function's own result. The
comparison test decodes both answers into Go values and holds them equal, so a field one side
writes and the other does not is a difference too.

The test links this library into its binary in the `leanlink` build, and `airlock-model`
(`Main.lean`) answers the same lines over a pipe in the untagged build. Nothing here is proved:
the comparison is the check of this file.
-/
namespace Airlock.Link

open LeanWire

/-! ## Reading the Go types -/

/-- One row. `pathPrefix`, `pathExact`, `host` and `operation` are `omitempty` in Go, so an absent
key is the empty string. `queryExact` is Go's `ExactQuery`, written `omitzero`: an absent key is an
unset query and a string is a set one, the empty string included. -/
def readAllow (j : J) (at_ : String) : Except String Allow := do
  let host ← match j.get "host" with
    | .null => pure none
    | .str h => pure (some h)
    | _ => throw s!"{at_}.host: expected a string"
  let queryExact ← match j.get "queryExact" with
    | .null => pure none
    | .str q => pure (some q)
    | _ => throw s!"{at_}.queryExact: expected a string"
  return { method := ← (j.get "method").str? s!"{at_}.method",
           pathPrefix := ← (j.get "pathPrefix").strOr s!"{at_}.pathPrefix",
           pathExact := ← (j.get "pathExact").strOr s!"{at_}.pathExact",
           queryExact, host, operation := ← (j.get "operation").strOr s!"{at_}.operation" }

def readStr (j : J) (at_ : String) : Except String String := j.str? at_

def readKind (j : J) (at_ : String) : Except String Kind := do
  return { name := ← (j.get "name").str? s!"{at_}.name",
           hosts := ← (j.get "hosts").slice? s!"{at_}.hosts" readStr,
           headers := ← (j.get "headers").slice? s!"{at_}.headers" readStr,
           variables := ← (j.get "variables").slice? s!"{at_}.variables" readStr,
           ways := ← (j.get "ways").slice? s!"{at_}.ways" readStr,
           allow := ← (j.get "allow").slice? s!"{at_}.allow" readAllow,
           placeholderPrefix := ← (j.get "placeholder_prefix").strOr s!"{at_}.placeholder_prefix",
           maxGrant := ← (j.get "max_grant").strOr s!"{at_}.max_grant" }

def readBinding (j : J) (at_ : String) : Except String Binding := do
  let inline ← match j.get "inline" with
    | .null => pure none
    | k => some <$> readKind k s!"{at_}.inline"
  return { name := ← (j.get "name").str? s!"{at_}.name",
           kind := ← (j.get "kind").str? s!"{at_}.kind",
           way := ← (j.get "way").str? s!"{at_}.way",
           allow := ← (j.get "allow").slice? s!"{at_}.allow" readAllow,
           inline }

def readRules (j : J) (at_ : String) : Except String Rules := do
  return { kinds := ← (j.get "kinds").list? s!"{at_}.kinds" readKind,
           names := ← (j.get "names").list? s!"{at_}.names" readBinding }

def readGrant (j : J) (at_ : String) : Except String Grant := do
  return { secret := ← (j.get "secret").str? s!"{at_}.secret",
           placeholder := ← (j.get "placeholder").str? s!"{at_}.placeholder" }

def readHeader (j : J) (at_ : String) : Except String (String × String) :=
  match j with
  | .arr [.str k, .str v] => .ok (k, v)
  | _ => .error s!"{at_}: expected a pair of strings"

def readRequest (j : J) (at_ : String) : Except String Request := do
  return { connectHost := ← (j.get "connectHost").str? s!"{at_}.connectHost",
           connectPort := ← (j.get "connectPort").nat? s!"{at_}.connectPort",
           sni := ← (j.get "sni").str? s!"{at_}.sni",
           hostHeader := ← (j.get "hostHeader").str? s!"{at_}.hostHeader",
           method := ← (j.get "method").str? s!"{at_}.method",
           path := ← (j.get "path").str? s!"{at_}.path",
           rawPath := ← (j.get "rawPath").str? s!"{at_}.rawPath",
           headers := ← (j.get "headers").list? s!"{at_}.headers" readHeader,
           query := ← (j.get "query").str? s!"{at_}.query",
           body := ← (j.get "body").str? s!"{at_}.body" }

private def unusedRequest : Request := ⟨"", 0, "", "", "", "", "", [], "", ""⟩

private def readAdmissionRequest (rules : Rules) (g : Grant) (j : J) (at_ : String) :
    Except String Request :=
  match j with
  | .null =>
    if g.placeholder.isEmpty || (kindOfRef rules (lookup rules g.secret)).all (·.hostList.isEmpty)
    then .ok unusedRequest
    else .error s!"{at_}: nil request"
  | _ => readRequest j at_

private def readOperationRequest (rules : Rules) (g : Grant) (j : J) (at_ : String) :
    Except String Request :=
  match j with
  | .null =>
    if (lookup rules g.secret).all fun b =>
      (b.allow.getD []).isEmpty && (kindOf rules b).all (fun k => (k.allow.getD []).isEmpty)
    then .ok unusedRequest
    else .error s!"{at_}: nil request"
  | _ => readRequest j at_

/-! ## Writing the Go types, as `encoding/json` writes them -/

def allowJ (a : Allow) : J :=
  let host := a.host.getD ""
  .object [("method", .str a.method, true), ("pathPrefix", .str a.pathPrefix, !a.pathPrefix.isEmpty),
    ("pathExact", .str a.pathExact, !a.pathExact.isEmpty),
    ("queryExact", .ofOption .str a.queryExact, a.queryExact.isSome),
    ("host", .str host, !host.isEmpty), ("operation", .str a.operation, !a.operation.isEmpty)]

def kindJ (k : Kind) : J :=
  .object [("name", .str k.name, true), ("hosts", .ofSlice .str k.hosts, true),
    ("headers", .ofSlice .str k.headers, true), ("variables", .ofSlice .str k.variables, true),
    ("ways", .ofSlice .str k.ways, true), ("allow", .ofSlice allowJ k.allow, true),
    ("placeholder_prefix", .str k.placeholderPrefix, !k.placeholderPrefix.isEmpty),
    ("max_grant", .str k.maxGrant, !k.maxGrant.isEmpty)]

def bindingJ (b : Binding) : J :=
  .object [("name", .str b.name, true), ("kind", .str b.kind, true), ("way", .str b.way, true),
    ("allow", .ofSlice allowJ b.allow, true), ("inline", .ofOption kindJ b.inline, b.inline.isSome)]

def requestJ (r : Request) : J :=
  .obj [("connectHost", .str r.connectHost), ("connectPort", .num r.connectPort),
    ("sni", .str r.sni), ("hostHeader", .str r.hostHeader), ("method", .str r.method),
    ("path", .str r.path), ("rawPath", .str r.rawPath),
    ("headers", .arr (r.headers.map fun (k, v) => .arr [.str k, .str v])),
    ("query", .str r.query), ("body", .str r.body)]

def errorJ (e : Option String) : J := .obj [("error", .ofOption .str e)]

/-! ## One call -/

def dispatch (call : J) : Except String J := do
  let fn ← (call.get "fn").str? "fn"
  let arg {α : Type} (key : String) (f : J → String → Except String α) : Except String α :=
    f (call.get key) s!"{fn}.{key}"
  match fn with
  | "Validate" => return errorJ (validateError (← arg "rules" readRules))
  | "CheckKind" => return errorJ (checkKind (← arg "kind" readKind))
  | "CheckRow" => return errorJ (checkRow (← arg "row" readAllow))
  | "ShellName" => return .bool (shellName (← arg "name" readStr))
  | "CanonicalScope" => return kindJ (canonicalScope (← arg "kind" readKind))
  | "CompareExactRoutes" =>
    let order := compareExactRoutes (← arg "a" readAllow) (← arg "b" readAllow)
    return .num (match order with | .lt => -1 | .eq => 0 | .gt => 1)
  | "Operation" =>
    let rules ← arg "rules" readRules
    let grant ← arg "grant" readGrant
    return .str (operationFor rules grant (← arg "request" (readOperationRequest rules grant)))
  | "PathUnder" => return .bool (pathUnder (← arg "prefix" readStr) (← arg "request" readRequest))
  | "Lookup" => return .ofOption bindingJ (lookup (← arg "rules" readRules) (← arg "name" readStr))
  | "Kind" => return .ofOption kindJ (rulesKind (← arg "rules" readRules) (← arg "name" readStr))
  | "KindOf" =>
    let b ← match call.get "binding" with
      | .null => pure none
      | j => some <$> readBinding j s!"{fn}.binding"
    return .ofOption kindJ (kindOfRef (← arg "rules" readRules) b)
  | "HostsOf" => return .ofSlice .str (hostsOf (← arg "rules" readRules) (← arg "name" readStr))
  | "HeaderNames" => return .ofStrings (headerNames (← arg "kind" readKind))
  | "HostBound" =>
    return .bool (hostBound (← arg "hosts" fun j at_ => j.list? at_ readStr) (← arg "host" readStr))
  | "HostShapeOK" => return .bool (hostShapeOK (← arg "host" readStr))
  | "AllowHosts" =>
    let (hosts, narrowed) := allowHosts (← arg "allow" fun j at_ => j.slice? at_ readAllow)
    return .obj [("hosts", .ofSlice .str hosts), ("narrowed", .bool narrowed)]
  | "Covers" =>
    return .bool (covers (← arg "old" fun j at_ => j.slice? at_ readAllow) (← arg "row" readAllow))
  | "Outside" =>
    return .ofSlice allowJ (outside (← arg "old" fun j at_ => j.slice? at_ readAllow)
      (← arg "rows" fun j at_ => j.list? at_ readAllow))
  | "Admit" =>
    let rules ← arg "rules" readRules
    let grant ← arg "grant" readGrant
    let (kind, reason) := match admit rules grant (← arg "request" (readAdmissionRequest rules grant)) with
      | .ok (_, k) => (kindJ k, "")
      | .error e => (.null, e)
    return .obj [("kind", kind), ("reason", .str reason)]
  | "Decide" =>
    let rules ← arg "rules" readRules
    let grant ← arg "grant" readGrant
    let (allow, reason) :=
      match decideReq rules grant (← arg "value" readStr) (← arg "request" (readAdmissionRequest rules grant)) with
      | .allow => (true, "")
      | .refuse e => (false, e)
    return .obj [("allow", .bool allow), ("reason", .str reason)]
  | "Rewrite" =>
    let rules ← arg "rules" readRules
    let grant ← arg "grant" readGrant
    return .ofOption requestJ
      (rewriteReq rules grant (← arg "value" readStr) (← arg "request" (readAdmissionRequest rules grant)))
  | "SwapForScan" =>
    return requestJ (swapForScan (← arg "kind" readKind) (← arg "placeholder" readStr) (← arg "request" readRequest))
  | "Carries" => return .bool (carries (← arg "value" readStr) (← arg "v" readStr))
  | "ParseDuration" =>
    let (ok, ns) := match parseDuration (← arg "s" readStr) with
      | some d => (true, d)
      | none => (false, 0)
    return .obj [("ok", .bool ok), ("ns", .num ns)]
  | "Quote" => return .str (goQuote (← arg "s" readStr))
  | _ => throw s!"no function {fn} in the airlock copy"

/-- The entry the Go test calls through cgo: one line of the call protocol in, its answer out. -/
@[export airlock_serve]
def serveLine (line : String) : String := serve dispatch line

end Airlock.Link
