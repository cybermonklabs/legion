import Policy.Model
import LeanWire

namespace Policy.Link

open LeanWire

def readStr (j : J) (at_ : String) : Except String String := j.str? at_

def readStrings (j : J) (at_ : String) : Except String (List String) := j.list? at_ readStr

def readOptionalStrings (j : J) (at_ : String) : Except String (Option (List String)) :=
  j.slice? at_ readStr

def readSecret (j : J) (at_ : String) : Except String Secret := do
  return { source := ← (j.get "source").str? s!"{at_}.source",
           owner := ← (j.get "owner").str? s!"{at_}.owner",
           tier := ← (j.get "tier").str? s!"{at_}.tier",
           requesters := ← (j.get "requesters").str? s!"{at_}.requesters",
           project := ← (j.get "project").str? s!"{at_}.project",
           projectChannels := ← (j.get "projectChannels").str? s!"{at_}.projectChannels",
           proxy := ← (j.get "proxy").str? s!"{at_}.proxy",
           requesterRole := ← (j.get "requesterRole").str? s!"{at_}.requesterRole",
           oneLiveToken := ← (j.get "oneLiveToken").bool? s!"{at_}.oneLiveToken",
           ownership := ← (j.get "ownership").int? s!"{at_}.ownership" }

def readRefusal (j : J) (at_ : String) : Except String Refusal := do
  return { reason := ← (j.get "reason").str? s!"{at_}.reason",
           detail := ← (j.get "detail").str? s!"{at_}.detail" }

def readGroup (j : J) (at_ : String) : Except String (Bool × List String) := do
  return (← (j.get "fresh").bool? s!"{at_}.fresh", ← readStrings (j.get "members") s!"{at_}.members")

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
                         of := ← (j.get "of").map? s!"{at_}.of" readOptionalStrings },
           groups := ← readGroups (j.get "groups") s!"{at_}.groups" }

def readRequester (j : J) (at_ : String) : Except String Requester := do
  return { operator := ← (j.get "operator").str? s!"{at_}.operator",
           service := ← (j.get "service").str? s!"{at_}.service",
           googleSessionService := ← (j.get "googleSessionService").str? s!"{at_}.googleSessionService",
           withheld := ← readStrings (j.get "withheld") s!"{at_}.withheld",
           restricted := ← (j.get "restricted").bool? s!"{at_}.restricted",
           projects := ← readStrings (j.get "projects") s!"{at_}.projects",
           named := ← readStrings (j.get "named") s!"{at_}.named",
           projectStates := ← (j.get "projectStates").map? s!"{at_}.projectStates" fun j at_ => j.int? at_,
           placementRole := ← (j.get "placementRole").str? s!"{at_}.placementRole" }

def sentinelName : Sentinel → String
  | .unknownSecret => "ErrUnknownSecret"
  | .servedOnlyAsProfiles => "ErrServedOnlyAsProfiles"
  | .profileRefused => "ErrProfileRefused"
  | .noProjectState => "ErrNoProjectState"

def sentinels : List Sentinel := [.unknownSecret, .servedOnlyAsProfiles, .profileRefused, .noProjectState]

def errorJ (e : GoError) : J :=
  .obj [("text", .str e.text), ("is", .ofStrings ((sentinels.filter e.is).map sentinelName))]

def decisionJ (d : Decision) : J :=
  .obj [("outcome", .str d.outcome), ("approver", .str d.approver), ("source", .str d.source),
    ("reason", .str d.reason), ("unreadGroups", .str d.unreadGroups)]

def groupsJ (groups : List String) : J :=
  J.ofSlice .str (if groups.isEmpty then none else some groups)

def dispatch (call : J) : Except String J := do
  let fn ← (call.get "fn").str? "fn"
  let arg {α : Type} (key : String) (f : J → String → Except String α) : Except String α :=
    f (call.get key) s!"{fn}.{key}"
  match fn with
  | "Evaluate" =>
    match evaluate (← arg "set" readSet) (← arg "name" readStr) (← arg "requester" readRequester) with
    | .ok d => return .obj [("decision", decisionJ d), ("error", .null)]
    | .error e => return .obj [("decision", decisionJ ⟨"", "", "", "", ""⟩), ("error", errorJ e)]
  | "ProjectRule" =>
    match projectRule (← arg "project" readStr) (← arg "requester" readRequester) with
    | .ok reason => return .obj [("reason", .str reason), ("error", .null)]
    | .error e => return .obj [("reason", .str ""), ("error", errorJ e)]
  | "ListsPrivate" => return .bool (listsPrivate (← arg "requester" readRequester))
  | "Groups" => return .bool (setGroups (← arg "set" readSet)).isSome
  | "SourceOf" =>
    let (source, ok) := sourceOf (← arg "set" readSet).profiles (← arg "name" readStr)
    return .obj [("source", .str source), ("ok", .bool ok)]
  | "ProfilesOf" =>
    return J.ofSlice .str (profilesOf (← arg "set" readSet) (← arg "name" readStr))
  | "RequesterNames" => return J.ofSlice .str (requesterNames (← arg "secret" readSecret))
  | "Withholds" =>
    return .bool (withholds (← arg "set" readSet) (← arg "requester" readRequester) (← arg "name" readStr))
  | "UnservedError" => return errorJ (unservedError (← arg "set" readSet) (← arg "name" readStr))
  | "Lists" =>
    let (listed, unread) := lists (← arg "secret" readSecret) (← arg "requester" readRequester)
      (setGroups (← arg "set" readSet))
    return .obj [("listed", .bool listed), ("unread", groupsJ unread)]
  | "RequesterRestriction" =>
    let (reason, unread) :=
      requesterRestriction (← arg "set" readSet) (← arg "name" readStr) (← arg "requester" readRequester)
    return .obj [("reason", .str reason), ("unreadGroups", groupsJ unread)]
  | "Type" => return .str (secretType (← arg "secret" readSecret))
  | "ParseTypeSource" =>
    let (secretType, storeSource, minted, err) := parseTypeSource (← arg "source" readStr)
    return .obj [("type", .str secretType), ("source", .str storeSource), ("minted", .bool minted),
      ("error", match err with | some e => errorJ e | none => .null)]
  | "Approver" => return .str (approver (← arg "secret" readSecret))
  | "CanonicalLogin" => return .str (canonicalLogin (← arg "s" readStr))
  | "GroupOf" =>
    let (address, ok) := match groupOf (← arg "approver" readStr) with
      | some a => (a, true)
      | none => ("", false)
    return .obj [("address", .str address), ("ok", .bool ok)]
  | "GroupStanding" =>
    let (group, listed, fresh, ok) :=
      groupStanding (setGroups (← arg "set" readSet)) (← arg "approver" readStr) (← arg "login" readStr)
    return .obj [("group", .str group), ("listed", .bool listed), ("fresh", .bool fresh), ("ok", .bool ok)]
  | "GroupAdmits" =>
    return .bool (groupAdmits (setGroups (← arg "set" readSet)) (← arg "approver" readStr) (← arg "login" readStr))
  | "Fields" => return .ofStrings (fields (← arg "s" readStr))
  | "TrimSpace" => return .str (trimSpace (← arg "s" readStr))
  | "Spaces" =>
    return .arr (((List.range 0x110000).filter fun n => n.isValidChar && goIsSpace (Char.ofNat n)).map
      fun n => .num (Int.ofNat n))
  | _ => throw s!"no function {fn} in the grant decision copy"

@[export policy_serve]
def serveLine (line : String) : String := serve dispatch line

end Policy.Link
