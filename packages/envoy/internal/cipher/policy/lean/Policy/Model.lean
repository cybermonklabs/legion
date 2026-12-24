import Policy.GoText

namespace Policy

structure Secret where
  source : String
  owner : String
  tier : String
  requesters : String
  project : String
  projectChannels : String
  proxy : String
  ownership : Int
  deriving Repr

structure Refusal where
  reason : String
  detail : String
  deriving Repr

structure Profiles where
  sources : List (String × String)
  of : List (String × Option (List String))

structure Groups where
  membership : String → String → Bool × Bool

structure PolicySet where
  secrets : List (String × Secret)
  profileRefused : List (String × Refusal)
  profiles : Profiles
  groups : Option Groups

def setGroups (s : PolicySet) : Option Groups := s.groups

structure Requester where
  operator : String
  service : String
  withheld : List String
  restricted : Bool
  projects : List String
  named : List String
  projectStates : List (String × Int)
  deriving Repr

structure Decision where
  outcome : String
  approver : String
  source : String
  reason : String
  deriving Repr, DecidableEq

inductive Sentinel where
  | unknownSecret
  | servedOnlyAsProfiles
  | profileRefused
  | noProjectState
  deriving Repr, DecidableEq

structure GoError where
  text : String
  sentinels : List Sentinel
  deriving Repr

def GoError.is (e : GoError) (s : Sentinel) : Bool := e.sentinels.contains s

def ownerPerson : Int := 0
def ownerShared : Int := 1
def ownerService : Int := 2
def ownerGroup : Int := 3

def projectPublic : Int := 1
def projectPrivate : Int := 2
def projectMissing : Int := 3

def tierAgent : String := "agent"

def automatic : String := "automatic"
def approval : String := "approval"
def deny : String := "deny"

def reasonRestrictedMember : String := "restricted-member"
def reasonProjectNotNamed : String := "project-not-named"
def reasonProjectMissing : String := "project-missing"
def reasonProjectChannelsNeedAirlock : String := "project-channels-need-airlock"
def reasonRequesterNotListed : String := "requester-not-listed"
def reasonRequesterGroupUnread : String := "requester-group-unread"

def anyoneApprover : String := "anyone"

def groupPrefix : String := "group:"

def errUnknownSecret : GoError := ⟨"no agent secret has this name", [.unknownSecret]⟩

def errNoProjectState : GoError :=
  ⟨"policy: a project-tagged secret was evaluated with no state for its project", [.noProjectState]⟩

def canonicalLogin (login : String) : String := foldASCII (trimSpace login)

def groupOf (approver : String) : Option String :=
  match cutPrefix approver groupPrefix with
  | some address => if address.isEmpty then none else some address
  | none => none

def groupStanding (groups : Option Groups) (approver login : String) : String × Bool × Bool × Bool :=
  match groupOf (canonicalLogin approver) with
  | none => ("", false, false, false)
  | some group =>
    match groups with
    | none => (group, false, false, true)
    | some g =>
      let login := canonicalLogin login
      let (listed, fresh) := g.membership group login
      (group, listed && !login.isEmpty, fresh, true)

def groupAdmits (groups : Option Groups) (approver login : String) : Bool :=
  let (_, listed, fresh, ok) := groupStanding groups approver login
  ok && listed && fresh

def listsPrivate (r : Requester) : Bool :=
  r.named.any fun project => (r.projectStates.lookup project).getD 0 == projectPrivate

def projectRule (project : String) (r : Requester) : Except GoError String :=
  if project.isEmpty then .ok "" else
  let state := (r.projectStates.lookup project).getD 0
  if state == projectPublic then .ok ""
  else if state == projectPrivate then
    if r.projects.contains project then .ok "" else .ok reasonProjectNotNamed
  else if state == projectMissing then .ok reasonProjectMissing
  else .error errNoProjectState

def sourceOf (p : Profiles) (name : String) : String × Bool :=
  match p.sources.lookup name with
  | some source => (source, true)
  | none => (name, false)

def profilesOf (s : PolicySet) (source : String) : Option (List String) :=
  (s.profiles.of.lookup source).getD none

def withholds (s : PolicySet) (r : Requester) (name : String) : Bool :=
  if r.withheld.isEmpty then false
  else
    let (source, _) := sourceOf s.profiles name
    r.withheld.any fun withheld => (sourceOf s.profiles withheld).1 == source

def notServedError (text : String) (kind : Sentinel) : GoError :=
  ⟨text, [kind, .unknownSecret]⟩

def unservedError (s : PolicySet) (name : String) : GoError :=
  match s.profileRefused.lookup name with
  | some refusal =>
    let why := if refusal.detail.isEmpty then refusal.reason else refusal.reason ++ " (" ++ refusal.detail ++ ")"
    notServedError (name ++ " is refused by the profiles file: " ++ why) .profileRefused
  | none =>
    let profiles := (profilesOf s name).getD []
    if profiles.isEmpty then errUnknownSecret
    else
      let served := profiles.filter fun profile => (s.secrets.lookup profile).isSome
      let text :=
        if served.isEmpty then
          name ++ " is served only through its profiles, and each of them is refused: " ++ ", ".intercalate profiles
        else name ++ " is served only through its profiles: ask for " ++ " or ".intercalate served
      notServedError text .servedOnlyAsProfiles

def requesterNames (secret : Secret) : Option (List String) :=
  if secret.requesters.isEmpty then none else some (fields secret.requesters)

def listsLoop (r : Requester) (groups : Option Groups) (operator : String) :
    List String → Bool → Bool × Bool
  | [], unread => (false, unread)
  | entry :: rest, unread =>
    let (_, member, fresh, ok) := groupStanding groups entry operator
    if ok then
      if !operator.isEmpty && member && fresh then (true, false)
      else listsLoop r groups operator rest (unread || (!operator.isEmpty && !fresh))
    else
      let person := entry.contains '@'
      if person && !operator.isEmpty && entry == operator then (true, false)
      else if !person && !r.service.isEmpty && entry == r.service then (true, false)
      else listsLoop r groups operator rest unread

def lists (secret : Secret) (r : Requester) (groups : Option Groups) : Bool × Bool :=
  listsLoop r groups (canonicalLogin r.operator) ((requesterNames secret).getD []) false

def approver (secret : Secret) : String :=
  if secret.ownership == ownerShared then anyoneApprover else secret.owner

def denied (source reason : String) : Decision :=
  { outcome := deny, approver := "", source, reason }

def ownerAndTier (s : PolicySet) (name : String) (r : Requester) (secret : Secret) : Decision :=
  if !secret.projectChannels.isEmpty && secret.proxy.isEmpty && listsPrivate r then
    denied secret.source reasonProjectChannelsNeedAirlock
  else
    let withheld := withholds s r name
    if secret.ownership == ownerService then
      { outcome := if r.service == secret.owner && !withheld then automatic else deny,
        approver := "", source := secret.source, reason := "" }
    else if secret.tier == tierAgent && !withheld && (secret.ownership == ownerShared ||
        (secret.ownership == ownerPerson && canonicalLogin r.operator == secret.owner) ||
        (secret.ownership == ownerGroup && groupAdmits (setGroups s) secret.owner r.operator)) then
      { outcome := automatic, approver := "", source := secret.source, reason := "" }
    else { outcome := approval, approver := approver secret, source := secret.source, reason := "" }

def evaluate (s : PolicySet) (name : String) (r : Requester) : Except GoError Decision :=
  match s.secrets.lookup name with
  | none =>
    let err := unservedError s name
    if r.restricted && (err.is .profileRefused || err.is .servedOnlyAsProfiles) then
      .ok (denied "" reasonRestrictedMember)
    else .error err
  | some secret =>
    if r.restricted then .ok (denied secret.source reasonRestrictedMember)
    else
      let refusedByRequesters : Option String :=
        if secret.requesters.isEmpty then none
        else match lists secret r (setGroups s) with
          | (true, _) => none
          | (false, unread) => some (if unread then reasonRequesterGroupUnread else reasonRequesterNotListed)
      match refusedByRequesters with
      | some reason => .ok (denied secret.source reason)
      | none =>
        match projectRule secret.project r with
        | .error e => .error ⟨e.text ++ ": " ++ name ++ " is tagged " ++ secret.project, e.sentinels⟩
        | .ok reason =>
          if !reason.isEmpty then .ok (denied secret.source reason)
          else .ok (ownerAndTier s name r secret)

end Policy
