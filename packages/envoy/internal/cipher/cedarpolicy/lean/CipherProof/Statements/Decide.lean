/-
Four obligations about the decision that reads what `compile` makes, at the Go commit that `translation.lock`
records. **None is proved.** The functions that they are about, `Snapshot.Decide`, `Compiled.entities` and
`Compiled.memberships`, are not in the translation yet, so each is stated of a relation: what the Go can give for
an input. To prove one is to show it of the relation that the translated function gives.

`CipherProof/Controls/Decide.lean` shows that each can hold, and that each refuses the fault it is here for.
-/
module

@[expose] public section

namespace CipherProof.Statements

/-- What `Snapshot.Decide` returns (`policy.Decision`) but for its reason, and its error. -/
structure Granted where
  outcome : String
  kind : String
  approver : String
  source : String
  policies : List String
  error : Option String

/-- After some denials `Decide` evaluates a second time (`snapshot.go:246-252`), over policies in which a service's
permits are open to every principal, so that the reason can tell a requester whom a rule names from one whom none
does. That answer may reach the reason and nothing else. `decides i second g reason` says that on the input `i`,
where the second evaluation would answer `second`, `Decide` can return `g` with `reason`. -/
def SecondQueryOnlyExplains {Input Answer : Type} (decides : Input → Answer → Granted → String → Prop) : Prop :=
  ∀ i s s' g g' r r', decides i s g r → decides i s' g' r' → g = g'

/-- The second evaluation makes its open policies from the ones that the snapshot stores (`label.go:72-92`), and
requests that run at once share the snapshot. `leaves σ i σ'` says that from the snapshot's memory `σ`, `Decide` on
the input `i` can leave `σ'`. -/
def DecideLeavesTheSnapshot {Memory Input : Type} (leaves : Memory → Input → Memory → Prop) : Prop :=
  ∀ σ i σ', leaves σ i σ' → σ' = σ

/-- A profile's own tier is on the profile's entity, which has its credential's where the profile has none, and the
credential's entity keeps the credential's (`entities.go:56-65`). `tiers profile credential p c` says that for a
profile and a credential with those tiers, the entities of a request can have the tiers `p` and `c`. -/
def ProfileTierIsItsOwn (tiers : String → String → String → String → Prop) : Prop :=
  ∀ profile credential p c, tiers profile credential p c →
    p = (if profile = "" then credential else profile) ∧ c = credential

/-- What is known of a requester and a group: it holds the requester, it does not, or it could not be read. -/
inductive Standing where
  | member
  | other
  | unread
  deriving DecidableEq

/-- What a group reader says of the requester. Where there is no reader, every group is unread. -/
def standing {Group : Type} (reader : Option (Group → Standing)) (g : Group) : Standing :=
  match reader with
  | none => .unread
  | some says => says g

/-- A group that could not be read is given as stale, and never as one that does not hold the requester, with no
reader at all as well (`entities.go:193-204`). `reads reader groups fresh stale` says that for the groups that the
policies name, `memberships` can return `fresh` and `stale`. -/
def UnreadGroupsAreStale {Group : Type}
    (reads : Option (Group → Standing) → List Group → List Group → List Group → Prop) : Prop :=
  ∀ reader groups fresh stale, reads reader groups fresh stale →
    fresh = groups.filter (fun g => decide (standing reader g = .member)) ∧
      stale = groups.filter (fun g => decide (standing reader g = .unread))

end CipherProof.Statements
