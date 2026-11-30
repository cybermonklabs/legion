import Policy.Model
import LeanWire

/-!
# The grant decision copy's side of the comparison

`policy_serve` answers one line of the call protocol (`LeanWire.serve`): each call names one Go
function of `Evaluate`'s call tree in `fn`, with its arguments as the comparison test writes them,
and its answer is that function's result as the test writes the Go function's own. The test holds
the two equal as decoded values.

The group reader crosses as a table, `null` for a set with none: for each group its last read's
freshness and the logins it lists. The test's own reader answers `Membership` from the same
table, so both sides read one reader; the copy reads it as a function and the proofs hold for any.

The test links this library into its binary in the `leanlink` build, and `policy-model`
(`Main.lean`) answers the same lines over a pipe in the untagged build. Nothing here is proved:
the comparison is the check of this file.
-/
namespace Policy.Link

open LeanWire

/-! ## Reading -/

def readStr (j : J) (at_ : String) : Except String String := j.str? at_

def readStrings (j : J) (at_ : String) : Except String (List String) := j.list? at_ readStr

def readSecret (j : J) (at_ : String) : Except String Secret := do
  return { source := ← (j.get "source").str? s!"{at_}.source",
           owner := ← (j.get "owner").str? s!"{at_}.owner",
           tier := ← (j.get "tier").str? s!"{at_}.tier",
           requesters := ← (j.get "requesters").str? s!"{at_}.requesters",
           project := ← (j.get "project").str? s!"{at_}.project",
           projectChannels := ← (j.get "projectChannels").str? s!"{at_}.projectChannels",
           proxy := ← (j.get "proxy").str? s!"{at_}.proxy",
           ownership := ← (j.get "ownership").int? s!"{at_}.ownership" }

def readRefusal (j : J) (at_ : String) : Except String Refusal := do
  return { reason := ← (j.get "reason").str? s!"{at_}.reason",
           detail := ← (j.get "detail").str? s!"{at_}.detail" }

/-- One group of the table: its read's freshness and the logins it lists. -/
def readGroup (j : J) (at_ : String) : Except String (Bool × List String) := do
  return (← (j.get "fresh").bool? s!"{at_}.fresh", ← readStrings (j.get "members") s!"{at_}.members")

/-- The test's group reader as the function `Membership` is: a group the table holds answers
whether it lists the login and its freshness, and any other group false and false, as the
broker's reader answers a group it never read. -/
def readGroups (j : J) (at_ : String) : Except String (Option Groups) :=
  match j with
  | .null => .ok none
  | _ => do
    let table ← (j.get "groups").map? s!"{at_}.groups" readGroup
    return some { membership := fun group login =>
      match table.lookup group with
      | some (fresh, members) => (members.contains login, fresh)
      | none => (false, false) }

def readSet (j : J) (at_ : String) : Except String PolicySet := do
  return { secrets := ← (j.get "secrets").map? s!"{at_}.secrets" readSecret,
           profileRefused := ← (j.get "profileRefused").map? s!"{at_}.profileRefused" readRefusal,
           profiles := { sources := ← (j.get "sources").map? s!"{at_}.sources" readStr,
                         of := ← (j.get "of").map? s!"{at_}.of" readStrings },
           groups := ← readGroups (j.get "groups") s!"{at_}.groups" }

def readRequester (j : J) (at_ : String) : Except String Requester := do
  return { operator := ← (j.get "operator").str? s!"{at_}.operator",
           service := ← (j.get "service").str? s!"{at_}.service",
           withheld := ← readStrings (j.get "withheld") s!"{at_}.withheld",
           restricted := ← (j.get "restricted").bool? s!"{at_}.restricted",
           projects := ← readStrings (j.get "projects") s!"{at_}.projects",
           named := ← readStrings (j.get "named") s!"{at_}.named",
           projectStates := ← (j.get "projectStates").map? s!"{at_}.projectStates" fun j at_ => j.int? at_ }

/-! ## Writing -/

def sentinelName : Sentinel → String
  | .unknownSecret => "ErrUnknownSecret"
  | .servedOnlyAsProfiles => "ErrServedOnlyAsProfiles"
  | .profileRefused => "ErrProfileRefused"
  | .noProjectState => "ErrNoProjectState"

/-- Every sentinel, in the order the test asks `errors.Is` of each. -/
def sentinels : List Sentinel := [.unknownSecret, .servedOnlyAsProfiles, .profileRefused, .noProjectState]

def errorJ (e : GoError) : J :=
  .obj [("text", .str e.text), ("is", .ofStrings ((sentinels.filter e.is).map sentinelName))]

def decisionJ (d : Decision) : J :=
  .obj [("outcome", .str d.outcome), ("approver", .str d.approver), ("source", .str d.source),
    ("reason", .str d.reason)]

/-! ## One call -/

def dispatch (call : J) : Except String J := do
  let fn ← (call.get "fn").str? "fn"
  let arg {α : Type} (key : String) (f : J → String → Except String α) : Except String α :=
    f (call.get key) s!"{fn}.{key}"
  match fn with
  | "Evaluate" =>
    match evaluate (← arg "set" readSet) (← arg "name" readStr) (← arg "requester" readRequester) with
    | .ok d => return .obj [("decision", decisionJ d), ("error", .null)]
    | .error e => return .obj [("decision", decisionJ ⟨"", "", "", ""⟩), ("error", errorJ e)]
  | "ProjectRule" =>
    match projectRule (← arg "project" readStr) (← arg "requester" readRequester) with
    | .ok reason => return .obj [("reason", .str reason), ("error", .null)]
    | .error e => return .obj [("reason", .str ""), ("error", errorJ e)]
  | "ListsPrivate" => return .bool (listsPrivate (← arg "requester" readRequester))
  | "Withholds" =>
    return .bool (withholds (← arg "set" readSet) (← arg "requester" readRequester) (← arg "name" readStr))
  | "UnservedError" => return errorJ (unservedError (← arg "set" readSet) (← arg "name" readStr))
  | "Lists" =>
    let (listed, unread) := lists (← arg "secret" readSecret) (← arg "requester" readRequester)
      (← arg "set" readSet).groups
    return .obj [("listed", .bool listed), ("unread", .bool unread)]
  | "Approver" => return .str (approver (← arg "secret" readSecret))
  | "CanonicalLogin" => return .str (canonicalLogin (← arg "s" readStr))
  | "GroupOf" =>
    let (address, ok) := match groupOf (← arg "approver" readStr) with
      | some a => (a, true)
      | none => ("", false)
    return .obj [("address", .str address), ("ok", .bool ok)]
  | "GroupStanding" =>
    let (group, listed, fresh, ok) :=
      groupStanding (← arg "set" readSet).groups (← arg "approver" readStr) (← arg "login" readStr)
    return .obj [("group", .str group), ("listed", .bool listed), ("fresh", .bool fresh), ("ok", .bool ok)]
  | "GroupAdmits" =>
    return .bool (groupAdmits (← arg "set" readSet).groups (← arg "approver" readStr) (← arg "login" readStr))
  | "Fields" => return .ofStrings (fields (← arg "s" readStr))
  | "TrimSpace" => return .str (trimSpace (← arg "s" readStr))
  | "Spaces" =>
    return .arr (((List.range 0x110000).filter fun n => n.isValidChar && goIsSpace (Char.ofNat n)).map
      fun n => .num (Int.ofNat n))
  | _ => throw s!"no function {fn} in the grant decision copy"

/-- The entry the Go test calls through cgo: one line of the call protocol in, its answer out. -/
@[export policy_serve]
def serveLine (line : String) : String := serve dispatch line

end Policy.Link
