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
import all Init.Data.String.Defs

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

/-! `ByteArray.toList` is the list of an array's bytes. Lean's core library has no lemma for
it, and `goString_inj` needs one. -/

theorem byteArray_toList_loop (bs : ByteArray) (i : Nat) (r : List UInt8) :
    ByteArray.toList.loop bs i r = r.reverse ++ bs.data.toList.drop i := by
  fun_induction ByteArray.toList.loop bs i r with
  | case1 i r h ih =>
    rw [ih]
    have hi : i < bs.data.toList.length := by simpa using h
    have hget : bs.get! i = bs.data.toList[i] := by
      rcases bs with ⟨arr⟩
      simp only [ByteArray.get!, Array.getElem_toList]
      exact getElem!_pos arr i h
    rw [List.drop_eq_getElem_cons hi, hget]
    simp
  | case2 i r h =>
    rw [List.drop_eq_nil_of_le (by simp; omega), List.append_nil]

theorem byteArray_toList_eq (bs : ByteArray) : bs.toList = bs.data.toList := by
  simp [ByteArray.toList, byteArray_toList_loop]

/-- A Lean string is determined by the Go string that holds it: `stringToGoString` is its UTF-8
bytes, and `String.toUTF8` is injective. So an entity id carries no condition at all. -/
theorem goString_inj {a b : String} (h : stringToGoString a = stringToGoString b) : a = b := by
  unfold stringToGoString at h
  have hbyte : ∀ x y : UInt8, BitVec.ofNat 8 x.toNat = BitVec.ofNat 8 y.toNat → x = y := by
    intro x y hxy
    have hx := x.toNat_lt
    have hy := y.toNat_lt
    have hn := congrArg BitVec.toNat hxy
    simp only [BitVec.toNat_ofNat] at hn
    apply UInt8.toNat_inj.mp
    omega
  have hl : a.toUTF8.toList = b.toUTF8.toList := (List.map_inj_right hbyte).mp h
  rw [byteArray_toList_eq, byteArray_toList_eq] at hl
  have hb : a.toUTF8 = b.toUTF8 := ByteArray.ext (Array.toList_inj.mp hl)
  exact String.toByteArray_inj.mp (by simpa using hb)

/-! `String.join` is declared in `Init.Data.String.Defs` with a sealed body, so this file
imports that module with `import all` and proves what it needs of it here. Nothing else in the
project asks for the body. -/

private theorem foldl_append_left (a : String) (xs : List String) :
    xs.foldl (· ++ ·) a = a ++ xs.foldl (· ++ ·) "" := by
  induction xs generalizing a with
  | nil => simp
  | cons x xs ih =>
    simp only [List.foldl_cons, String.empty_append]
    rw [ih (a ++ x), ih x, String.append_assoc]

theorem join_nil : String.join [] = "" := by
  unfold String.join
  simp

theorem join_cons (x : String) (xs : List String) :
    String.join (x :: xs) = x ++ String.join xs := by
  unfold String.join
  simp only [List.foldl_cons, String.empty_append]
  exact foldl_append_left x xs

/-- A name of one segment holding no `:` is the only name that writes its string. The condition
is on the name asked about and on no other: a name with a path writes a string holding `"::"`,
so it cannot write this one, and a name without a path writes its id. This is what replaces a
condition on the parsed type name in a policy's scope, which nobody can vouch for. -/
theorem toString_inj_of_simple {t₁ t₂ : EntityType} (hp : t₂.path = [])
    (hcol : ':' ∉ t₂.id.toList) (h : toString t₁ = toString t₂) : t₁ = t₂ := by
  have ht₂ : toString t₂ = t₂.id := by
    obtain ⟨i₂, p₂⟩ := t₂
    simp only at hp
    subst hp
    simp [toString, join_nil]
  obtain ⟨i₁, p₁⟩ := t₁
  cases p₁ with
  | nil =>
    have ht₁ : toString ({ id := i₁, path := [] } : EntityType) = i₁ := by
      simp [toString, join_nil]
    rw [ht₁, ht₂] at h
    obtain ⟨i₂, p₂⟩ := t₂
    simp only at hp h
    subst hp
    subst h
    rfl
  | cons q qs =>
    exfalso
    apply hcol
    have hcons : toString ({ id := i₁, path := q :: qs } : EntityType) =
        q ++ "::" ++ toString ({ id := i₁, path := qs } : EntityType) := by
      simp [toString, join_cons, String.append_assoc]
    rw [← ht₂, ← h, hcons]
    simp [String.toList_append]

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

/-- One Go `EntityUID` holds one Cedar `EntityUID`. The only condition is on the name asked
about, `u₂.ty`: one segment, no `:`. The name on the other side is the one a policy's scope
carries, which is parsed and unconstrained. -/
theorem EntityUIDHolds.inj {g₁ g₂ : GoEntityUID} {u₁ u₂ : EntityUID}
    (hp : u₂.ty.path = []) (hcol : ':' ∉ u₂.ty.id.toList)
    (h₁ : EntityUIDHolds g₁ u₁) (h₂ : EntityUIDHolds g₂ u₂) : g₁ = g₂ ↔ u₁ = u₂ := by
  obtain ⟨ht₁, hi₁⟩ := h₁
  obtain ⟨ht₂, hi₂⟩ := h₂
  constructor
  · intro h
    have hgt : goEntityType u₁.ty = goEntityType u₂.ty := by rw [← ht₁, ← ht₂, h]
    have hgi : stringToGoString u₁.eid = stringToGoString u₂.eid := by rw [← hi₁, ← hi₂, h]
    have hty : u₁.ty = u₂.ty :=
      toString_inj_of_simple hp hcol (goString_inj hgt)
    have hid : u₁.eid = u₂.eid := goString_inj hgi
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
theorem EntityUIDHolds.fields_beq {g₁ g₂ : GoEntityUID} {u₁ u₂ : EntityUID}
    (hp : u₂.ty.path = []) (hcol : ':' ∉ u₂.ty.id.toList)
    (h₁ : EntityUIDHolds g₁ u₁) (h₂ : EntityUIDHolds g₂ u₂) :
    (decide (g₁.Type' = g₂.Type') && decide (g₁.ID' = g₂.ID')) = (u₁ == u₂) := by
  have h := EntityUIDHolds.inj hp hcol h₁ h₂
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
