import Policy.GoText

/-!
# Cipher's grant decision

The copy of `policy.(*Set).Evaluate` (`packages/envoy/internal/cipher/policy/evaluate.go`) and
every function it calls in `policy` and `record`: `ProjectRule`, `Requester.ListsPrivate`,
`Set.Withholds`, `Set.unservedError` with `Set.ProfilesOf` and `Profiles.SourceOf` and
`Profiles.Of`, `Set.Groups`, `Secret.lists` with `Secret.requesterNames`, `Secret.approver`,
`record.CanonicalLogin`, `record.GroupStanding`, `record.GroupOf` and `record.GroupAdmits`. Each
definition here is named after its Go function, and the comparison test drives the two against
each other through `Policy/Link.lean`.

A Go map is an association list here, each key once, as `encoding/json` writes a map, and a
lookup of a key the map does not hold answers what the Go's does: the zero value. A Go
`ProjectState` and the policy's unexported `ownerKind` are integers, so a value of neither's named
constants is compared as the Go compares it, to no constant. The group reader is a function:
`record.Groups` is an interface whose `Membership` the Go calls, so the copy holds whatever answer
it gives as one function of the group and the login.
-/
namespace Policy

/-! ## Data -/

/-- The fields of Go's `policy.Secret` that `Evaluate`'s call tree reads. -/
structure Secret where
  source : String
  owner : String
  tier : String
  requesters : String
  project : String
  projectChannels : String
  proxy : String
  /-- The unexported `ownerKind`: 0 a person, 1 shared, 2 a service, 3 a group. -/
  ownership : Int
  deriving Repr

/-- The fields of Go's `policy.Refusal` that `unservedError` reads. -/
structure Refusal where
  reason : String
  detail : String
  deriving Repr

/-- What Go's `policy.Profiles` answers `Evaluate`'s call tree: `SourceOf` reads `sources`, the
source each profile of the file names by its name (the Go's `index` into its `list`), and `Of`
reads `of`, each source's profiles of other names. -/
structure Profiles where
  sources : List (String × String)
  of : List (String × List String)

/-- Go's `record.Groups`: who the broker's group reader last read in a group. `membership group
login` is the Go's `Membership(group, login)`: whether its last good read listed the login, and
whether that read is fresh. -/
structure Groups where
  membership : String → String → Bool × Bool

/-- The fields of Go's `policy.Set` that `Evaluate`'s call tree reads: its secrets by name, the
names the profiles file refuses, the profiles file, and the group reader (`none` for a set no
`Current` published). -/
structure PolicySet where
  secrets : List (String × Secret)
  profileRefused : List (String × Refusal)
  profiles : Profiles
  groups : Option Groups

/-- Go's `Set.Groups`: the set's group reader, `none` for a set no `Current` published. -/
def setGroups (s : PolicySet) : Option Groups := s.groups

/-- Go's `policy.Requester`. -/
structure Requester where
  operator : String
  service : String
  withheld : List String
  restricted : Bool
  projects : List String
  named : List String
  projectStates : List (String × Int)
  deriving Repr

/-- Go's `policy.Decision`. -/
structure Decision where
  outcome : String
  approver : String
  source : String
  reason : String
  deriving Repr, DecidableEq

/-- The error values `Evaluate` answers, by the sentinel `errors.Is` matches them to. -/
inductive Sentinel where
  | unknownSecret
  | servedOnlyAsProfiles
  | profileRefused
  | noProjectState
  deriving Repr, DecidableEq

/-- An error as the Go's `error` value answers it: its text, and each sentinel `errors.Is`
matches it to. -/
structure GoError where
  text : String
  sentinels : List Sentinel
  deriving Repr

def GoError.is (e : GoError) (s : Sentinel) : Bool := e.sentinels.contains s

/-! ## Constants -/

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

/-- `record.AnyoneApprover`. -/
def anyoneApprover : String := "anyone"

/-- `record.GroupPrefix`. -/
def groupPrefix : String := "group:"

/-- `policy.ErrUnknownSecret`. -/
def errUnknownSecret : GoError := ⟨"no agent secret has this name", [.unknownSecret]⟩

/-- `policy.ErrNoProjectState`. -/
def errNoProjectState : GoError :=
  ⟨"policy: a project-tagged secret was evaluated with no state for its project", [.noProjectState]⟩

/-! ## `record` -/

/-- `record.CanonicalLogin`, which is `fold.Login`: the login with its leading and trailing white
space cut off and `A`-`Z` lowered. -/
def canonicalLogin (login : String) : String := foldASCII (trimSpace login)

/-- `record.GroupOf`: the bare address of a group approver, `group:<address>`, and `none` for any
other approver, the prefix with no address after it among them. -/
def groupOf (approver : String) : Option String :=
  match cutPrefix approver groupPrefix with
  | some address => if address.isEmpty then none else some address
  | none => none

/-- `record.GroupStanding`: the group the approver names (`""` for no group), whether its last
good read lists the login, whether that read is fresh, and whether the approver is a group at all.
A missing group reader is a group never read, and an empty login is listed in no group. -/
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

/-- `record.GroupAdmits`: the group the approver names lists the login in a fresh read. -/
def groupAdmits (groups : Option Groups) (approver login : String) : Bool :=
  let (_, listed, fresh, ok) := groupStanding groups approver login
  ok && listed && fresh

/-! ## `policy` -/

/-- `Requester.ListsPrivate`: a project the credential names, before the visibility filter, is
private. -/
def listsPrivate (r : Requester) : Bool :=
  r.named.any fun project => (r.projectStates.lookup project).getD 0 == projectPrivate

/-- `ProjectRule`: what a secret tagged with `project` answers `r`, as far as that tag decides:
`""` for no tag, a public project and a private one `r`'s `projects` name; the not-named reason
for a private one they do not name; the missing reason for a key Dispatch holds no project for;
and `ErrNoProjectState` for a project `r` holds no state for, or a state of no constant. -/
def projectRule (project : String) (r : Requester) : Except GoError String :=
  if project.isEmpty then .ok "" else
  let state := (r.projectStates.lookup project).getD 0
  if state == projectPublic then .ok ""
  else if state == projectPrivate then
    if r.projects.contains project then .ok "" else .ok reasonProjectNotNamed
  else if state == projectMissing then .ok reasonProjectMissing
  else .error errNoProjectState

/-- `Profiles.SourceOf`: the source a profile of that name names, or the name itself. -/
def sourceOf (p : Profiles) (name : String) : String := (p.sources.lookup name).getD name

/-- `Profiles.Of`, and so `Set.ProfilesOf`: the profiles of other names made from `source`. -/
def profilesOf (s : PolicySet) (source : String) : List String := (s.profiles.of.lookup source).getD []

/-- `Set.Withholds`: whether a withheld name of `r` is served from `name`'s source. -/
def withholds (s : PolicySet) (r : Requester) (name : String) : Bool :=
  if r.withheld.isEmpty then false
  else
    let source := sourceOf s.profiles name
    r.withheld.any fun withheld => sourceOf s.profiles withheld == source

/-- `Set.unservedError`: the error for a name the set does not serve. -/
def unservedError (s : PolicySet) (name : String) : GoError :=
  match s.profileRefused.lookup name with
  | some refusal =>
    let why := if refusal.detail.isEmpty then refusal.reason else refusal.reason ++ " (" ++ refusal.detail ++ ")"
    ⟨name ++ " is refused by the profiles file: " ++ why, [.unknownSecret, .profileRefused]⟩
  | none =>
    let profiles := profilesOf s name
    if profiles.isEmpty then errUnknownSecret
    else
      let served := profiles.filter fun profile => (s.secrets.lookup profile).isSome
      let text :=
        if served.isEmpty then
          name ++ " is served only through its profiles, and each of them is refused: " ++ ", ".intercalate profiles
        else name ++ " is served only through its profiles: ask for " ++ " or ".intercalate served
      ⟨text, [.unknownSecret, .servedOnlyAsProfiles]⟩

/-- `Secret.requesterNames`: the requesters tag as a list, none for an empty tag. -/
def requesterNames (secret : Secret) : List String :=
  if secret.requesters.isEmpty then [] else fields secret.requesters

/-- The loop of `Secret.lists` over the entries left, with `unread` so far. -/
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

/-- `Secret.lists`: whether the secret's requesters name `r` (listed), and for a requester they
do not name, whether a group entry whose read is not fresh might (unread). -/
def lists (secret : Secret) (r : Requester) (groups : Option Groups) : Bool × Bool :=
  listsLoop r groups (canonicalLogin r.operator) (requesterNames secret) false

/-- `Secret.approver`: who decides an approval request for the secret. -/
def approver (secret : Secret) : String :=
  if secret.ownership == ownerShared then anyoneApprover else secret.owner

/-- A `Deny` of `reason` for a secret read from `source`. -/
def denied (source reason : String) : Decision :=
  { outcome := deny, approver := "", source, reason }

/-- `Evaluate`'s answer for a secret the set serves, once the restricted rule, the requesters rule
and the project rule let it through: the project-channels rule, and then owner and tier. -/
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

/-- `Set.Evaluate`: `r`'s ask for `name`, or the error the Go answers with a zero `Decision`. -/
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
