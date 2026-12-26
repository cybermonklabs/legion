/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).

Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy` and the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names.
-/

module

public import CipherProof.Statements.Slice
public import Perennial.Code.github_com.cedar_policy.cedar_go.x.exp.ast

@[expose] public section

namespace Perennial.CipherBridge

open Cedar.Spec

section rel
variable [GooseExts] [GoGlobalContext]

/-- cedar-go's `types.EntityUID`: a type name and an id, both Go strings. -/
abbrev GoEntityUID : Type := github_com.cedar_policy.cedar_go.types.EntityUID

/-- The Go string of a Cedar entity type: cedar-go keeps a fully qualified type name as one
`types.Path`, and `ToString Name` writes that name the same way. -/
def goEntityType (t : EntityType) : GoString :=
  stringToGoString (toString t)
/-- A Go type name and the Cedar entity type it holds: the string `ToString` writes for the
name. Encoding, not decoding: every Cedar entity type has a Go type name, so no entity is
outside the relation. -/
def EntityTypeHolds (g : GoString) (t : EntityType) : Prop :=
  g = goEntityType t

/-- A Go `types.EntityUID` and the Cedar `EntityUID` it holds, field by field. -/
def EntityUIDHolds (g : GoEntityUID) (u : EntityUID) : Prop :=
  g.Type' = goEntityType u.ty ∧ g.ID' = stringToGoString u.eid

/-- A Cedar name no second name writes the string of: no segment of it holds a `:`.
`ToString Name` joins the path with `"::"`, so `{ id := "B", path := ["A"] }` and
`{ id := "A::B", path := [] }` write the same string, and only this condition separates them.
Who makes it true: cedar-go's policy parser builds a type name by splitting the text at `"::"`,
so no segment it produces holds a `:`, and the constant names of `uid("Credential", …)` and its
siblings hold none. -/
def Segmented (t : EntityType) : Prop :=
  ∀ s ∈ t.id :: t.path, s.contains ':' = false

/--
The two facts about the encodings that let a Go entity equality be read as a Cedar one.

`goString_inj` is true and is not proved here: `String.toUTF8` is injective, and Legion's
`Legion/Proof/Daemon/Strings.lean:32` at `317aa6310f78` proves exactly this statement at these
pins. `toString_inj` is false without `Segmented` and true with it. Neither is a fact about
cedar-go or about the Go translation: both are facts about Cedar's `Name` and Lean's `String`,
and they are named here so that a reader sees where the Cedar reading of a Go equality rests.
-/
structure EntityCoding : Prop where
  goString_inj : ∀ a b : String, stringToGoString a = stringToGoString b → a = b
  toString_inj : ∀ t₁ t₂ : EntityType, Segmented t₁ → Segmented t₂ →
    toString t₁ = toString t₂ → t₁ = t₂

/-- The entity type names this engine builds: the Go string literals at the `uid(...)` call
sites of `internal/cipher/cedarpolicy`, with `uid` (entities.go:236) the only constructor —
`Action` (decide.go:53, snapshot.go:50, 66, 263, principalclasses.go:17), `Credential`
(entities.go:57, snapshot.go:50, 242, 281, 288), `Profile` (snapshot.go:66, 287), `Person`
(entities.go:77, principalclasses.go:115), `Service` (entities.go:91,
principalclasses.go:122), `Workload` (entities.go:96, principalclasses.go:119),
`GitHubAccount` (entities.go:176, 215) and `GitHubRepository` (entities.go:216). Each is one
segment, so each is a Cedar name with an empty path. -/
def engineTypeNames : List EntityType :=
  [{ id := "Action", path := [] },
   { id := "Credential", path := [] },
   { id := "Profile", path := [] },
   { id := "Person", path := [] },
   { id := "Service", path := [] },
   { id := "Workload", path := [] },
   { id := "GitHubAccount", path := [] },
   { id := "GitHubRepository", path := [] }]

/-- `Segmented` holds of every type name this engine builds, so the premise of
`EntityUIDHolds.inj` is discharged here for them rather than left to a caller. An entity id is
never asked for it: `stringToGoString` is injective on every string, so a credential name, a
login or an `owner/repo` carries no condition. -/
theorem segmented_engineTypeNames : ∀ t ∈ engineTypeNames, Segmented t := by
  first
    | decide
    | simp [engineTypeNames, Segmented]

theorem segmented_of_engine {u : EntityUID} (h : u.ty ∈ engineTypeNames) : Segmented u.ty :=
  segmented_engineTypeNames _ h

/-- A Go scope node and the Cedar `Scope` it holds. `x/exp/ast` declares six scope node types;
the sixth, `ScopeTypeInSet`, is an action scope alone, and is `ActionScopeHolds`'s case. -/
def ScopeHolds (g : GoInterface) (s : Scope) : Prop :=
  match s with
  | .any =>
      g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty
        #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.mk)
  | .eq u =>
      ∃ e : GoEntityUID, EntityUIDHolds e u ∧
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e)
  | .mem u =>
      ∃ e : GoEntityUID, EntityUIDHolds e u ∧
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.mk e)
  | .is t =>
      ∃ p : GoString, EntityTypeHolds p t ∧
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.mk p)
  | .isMem t u =>
      ∃ (p : GoString) (e : GoEntityUID), EntityTypeHolds p t ∧ EntityUIDHolds e u ∧
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.mk p e)

/-- A Go scope node and the Cedar `ActionScope` it holds. `action in [...]` is cedar-go's
`ScopeTypeInSet`, whose `Entities` is a slice: a slice is a heap object, and `scopeCanMatch`
reads no element of it, so this relation names the node type and leaves the elements free. -/
def ActionScopeHolds (g : GoInterface) (a : ActionScope) : Prop :=
  match a with
  | .actionScope s => ScopeHolds g s
  | .actionInAny _ =>
      ∃ sl : GoSlice,
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.mk sl)

/-- A Go scope node and the Cedar `ResourceScope` it holds. -/
def ResourceScopeHolds (g : GoInterface) (r : ResourceScope) : Prop :=
  match r with
  | .resourceScope s => ScopeHolds g s

/-- One Go `EntityUID` holds one Cedar `EntityUID`. The premises are `EntityCoding` and the
two names' `Segmented`: without them the claim is false, because two Cedar names can write one
Go type name. -/
theorem EntityUIDHolds.inj {g₁ g₂ : GoEntityUID} {u₁ u₂ : EntityUID} (hc : EntityCoding)
    (s₁ : Segmented u₁.ty) (s₂ : Segmented u₂.ty)
    (h₁ : EntityUIDHolds g₁ u₁) (h₂ : EntityUIDHolds g₂ u₂) : g₁ = g₂ ↔ u₁ = u₂ := by
  obtain ⟨ht₁, hi₁⟩ := h₁
  obtain ⟨ht₂, hi₂⟩ := h₂
  constructor
  · intro h
    have hgt : goEntityType u₁.ty = goEntityType u₂.ty := by rw [← ht₁, ← ht₂, h]
    have hgi : stringToGoString u₁.eid = stringToGoString u₂.eid := by rw [← hi₁, ← hi₂, h]
    have hty : u₁.ty = u₂.ty :=
      hc.toString_inj _ _ s₁ s₂ (hc.goString_inj _ _ hgt)
    have hid : u₁.eid = u₂.eid := hc.goString_inj _ _ hgi
    obtain ⟨t₁, i₁⟩ := u₁
    obtain ⟨t₂, i₂⟩ := u₂
    simp_all
  · intro h
    subst h
    have hty : g₁.Type' = g₂.Type' := by rw [ht₁, ht₂]
    have hid : g₁.ID' = g₂.ID' := by rw [hi₁, hi₂]
    obtain ⟨t₁, i₁⟩ := g₁
    obtain ⟨t₂, i₂⟩ := g₂
    simp_all

/-- Go compares two `EntityUID` values field by field (`go_eq_struct`), and that answer is `==`
of the two Cedar entities. This is what carries the equality scope's case of `scopeCanMatch`.
The Goose structure has no `DecidableEq`, so the Go side is written field by field, which is
also the shape the struct comparison steps to. -/
theorem EntityUIDHolds.fields_beq {g₁ g₂ : GoEntityUID} {u₁ u₂ : EntityUID} (hc : EntityCoding)
    (s₁ : Segmented u₁.ty) (s₂ : Segmented u₂.ty)
    (h₁ : EntityUIDHolds g₁ u₁) (h₂ : EntityUIDHolds g₂ u₂) :
    (decide (g₁.Type' = g₂.Type') && decide (g₁.ID' = g₂.ID')) = (u₁ == u₂) := by
  have h := EntityUIDHolds.inj hc s₁ s₂ h₁ h₂
  have hsplit : (g₁ = g₂) ↔ (g₁.Type' = g₂.Type' ∧ g₁.ID' = g₂.ID') := by
    obtain ⟨a, b⟩ := g₁
    obtain ⟨c, d⟩ := g₂
    simp
  by_cases hg : g₁ = g₂
  · rw [decide_eq_true (hsplit.mp hg).1, decide_eq_true (hsplit.mp hg).2]
    simp [h.mp hg]
  · have hu : ¬ (u₁ = u₂) := fun hu => hg (h.mpr hu)
    by_cases ht : g₁.Type' = g₂.Type'
    · have hi : ¬ (g₁.ID' = g₂.ID') := fun hi => hg (hsplit.mpr ⟨ht, hi⟩)
      rw [decide_eq_false hi, Bool.and_false]
      simp [hu]
    · rw [decide_eq_false ht, Bool.false_and]
      simp [hu]

/-- The relation holds of a pair, and of every pair: the Go value is the encoding of the Cedar
entity, so each conjunct is the definition. A relation that nothing satisfies, which would make
every theorem over it empty, fails here. -/
theorem EntityUIDHolds.sample (u : EntityUID) :
    EntityUIDHolds ⟨goEntityType u.ty, stringToGoString u.eid⟩ u :=
  ⟨rfl, rfl⟩

/-! The six Go scope node types `x/exp/ast` declares, each with the Cedar scope it holds: the
relation leaves no node type of the interface's type set without an image. -/

theorem ScopeHolds.all_node :
    ScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.mk)) .any := rfl

theorem ScopeHolds.eq_node (e : GoEntityUID) (u : EntityUID) (h : EntityUIDHolds e u) :
    ScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e)) (.eq u) :=
  ⟨e, h, rfl⟩

theorem ScopeHolds.in_node (e : GoEntityUID) (u : EntityUID) (h : EntityUIDHolds e u) :
    ScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.mk e)) (.mem u) :=
  ⟨e, h, rfl⟩

theorem ScopeHolds.is_node (p : GoString) (t : EntityType) (h : EntityTypeHolds p t) :
    ScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.mk p)) (.is t) :=
  ⟨p, h, rfl⟩

theorem ScopeHolds.isIn_node (p : GoString) (e : GoEntityUID) (t : EntityType) (u : EntityUID)
    (ht : EntityTypeHolds p t) (hu : EntityUIDHolds e u) :
    ScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.mk p e)) (.isMem t u) :=
  ⟨p, e, ht, hu, rfl⟩

theorem ActionScopeHolds.inSet_node (sl : GoSlice) (us : List EntityUID) :
    ActionScopeHolds (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
      #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.mk sl)) (.actionInAny us) :=
  ⟨sl, rfl⟩


/-! A scope node type that is not `ScopeTypeEq` makes the type assertion of `scopeCanMatch`
fail. Each is a `go.GoType.Named` at the Go type's package-qualified name, so the two differ in
that name. -/

theorem all_ne_eq :
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := by
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
  intro h
  injection h with h1
  simp at h1

theorem in_ne_eq :
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := by
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
  intro h
  injection h with h1
  simp at h1

theorem inSet_ne_eq :
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := by
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
  intro h
  injection h with h1
  simp at h1

theorem is_ne_eq :
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := by
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
  intro h
  injection h with h1
  simp at h1

theorem isIn_ne_eq :
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := by
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
    github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
  intro h
  injection h with h1
  simp at h1
end rel

end Perennial.CipherBridge
