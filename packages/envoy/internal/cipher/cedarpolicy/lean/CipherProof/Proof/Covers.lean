/-
`scopeCovers` (`snapshot.go:311-327`), which says whether a policy's scope covers an entity, for each kind of
scope, and Go's `slices.Contains` at entities, which it calls.
-/
module

public import CipherProof.Proof.ProfileLoop

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.cedar_policy.cedar_go.x.exp.ast

section contains
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [slices_sem : slices.Assumptions]

/-- Two Go entities are equal exactly when their type and their id are. -/
theorem uidEq_iff' {a b : GoEntityUID} : a = b ↔ (a.Type' = b.Type' ∧ a.ID' = b.ID') := by
  obtain ⟨t₁, i₁⟩ := a
  obtain ⟨t₂, i₂⟩ := b
  simp

/--
`slices.Index` at entities: the index it answers is at least zero exactly when the entity is in
the slice. The loop's own first-index property is not needed by `Contains` and is not stated.
-/
theorem wp_slices_Index (s : GoSlice) (dq : DFrac) (xs : List GoEntityUID) (v : GoEntityUID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.slices ∗ (s ↦*{dq} xs : IProp GF) }}
      (App (App (Val #(functions slices.Index'
          [go.GoType.SliceType github_com.cedar_policy.cedar_go.types.EntityUID.ty,
            github_com.cedar_policy.cedar_go.types.EntityUID.ty])) (Val #s)) (Val #v))
    {{ (r : w64), RET #r; (s ↦*{dq} xs : IProp GF) ∗ ⌜0 ≤ sint.Z r ↔ v ∈ xs⌝ }} := by
  wp_start as Hs
  wp_auto
  ihave %Hlen := ownSlice_len $$ Hs
  rename_i k_ptr
  irename : (k_ptr ↦ zero_val w64 : IProp GF) => k
  ihave IH : iprop(∃ n kv : w64,
      "i" ∷ i_ptr ↦ n ∗
      "k" ∷ k_ptr ↦ kv ∗
      "%Hn" ∷ ⌜0 ≤ sint.Z n ∧ sint.Z n ≤ sint.Z s.len⌝ ∗
      "%Hpre" ∷ ⌜∀ (j : Nat) (y : GoEntityUID), j < (sint.Z n).toNat → xs[j]? = some y →
        y ≠ v⌝) $$ [i k]
  · iexists _, _
    iframe
    ipureintro
    refine ⟨⟨by word, by word⟩, ?_⟩
    intro j y hj _
    simp at hj
  wp_for IH
  wp_if_destruct
  · have Hlt : (sint.Z n).toNat < xs.length := by word
    obtain ⟨x, Hx⟩ : ∃ x, xs[(sint.Z n).toNat]? = some x :=
      ⟨_, List.getElem?_eq_getElem Hlt⟩
    have Hmem : x ∈ xs := List.mem_of_getElem? Hx
    simp only [show 0 ≤ sint.Z n ∧ sint.Z n < sint.Z s.len from ⟨Hn.1, Hif⟩, _root_.and_self,
      ↓reduceIte]
    wp_apply wp_load_slice_index s (sint.Z n) xs dq x Hn.1 $$ [Hs] with Hs
    · iframe; ipureintro; exact Hx
    simp only [show 0 ≤ sint.Z n ∧ sint.Z n < sint.Z s.len from ⟨Hn.1, Hif⟩, _root_.and_self,
      ↓reduceIte]
    wp_apply wp_load_slice_index s (sint.Z n) xs dq x Hn.1 $$ [Hs] with Hs
    · iframe; ipureintro; exact Hx
    wp_if_destruct
    · have Htype := Hif
      wp_if_destruct
      · have hvx : v = x := uidEq_iff'.mpr ⟨Htype, Hif⟩
        wp_for_post
        iapply HΦ
        iframe
        ipureintro
        refine Iff.intro (fun _ => ?_) (fun _ => Hn.1)
        rw [hvx]
        exact Hmem
      · have hne : x ≠ v := fun h => Hif (by rw [h])
        wp_for_post
        iframe
        iexists _, _
        iframe
        ipureintro
        refine ⟨⟨by word, by word⟩, ?_⟩
        intro j y hj hy
        by_cases hjn : j < (sint.Z n).toNat
        · exact Hpre j y hjn hy
        · have hj' : j = (sint.Z n).toNat := by word
          subst hj'
          rw [Hx] at hy
          cases hy
          exact hne
    · have hne : x ≠ v := fun h => Hif (by rw [h])
      wp_for_post
      iframe
      iexists _, _
      iframe
      ipureintro
      refine ⟨⟨by word, by word⟩, ?_⟩
      intro j y hj hy
      by_cases hjn : j < (sint.Z n).toNat
      · exact Hpre j y hjn hy
      · have hj' : j = (sint.Z n).toNat := by word
        subst hj'
        rw [Hx] at hy
        cases hy
        exact hne
  · iapply HΦ
    iframe
    ipureintro
    constructor
    · intro h
      exfalso
      word
    · intro hmem
      exfalso
      obtain ⟨j, hj, hjx⟩ := List.getElem_of_mem hmem
      exact Hpre j v (by word) (by rw [List.getElem?_eq_getElem hj, hjx]) rfl

/-- `slices.Contains` at entities: `Index(s, v) >= 0`, which is membership. -/
theorem wp_slices_Contains (s : GoSlice) (dq : DFrac) (xs : List GoEntityUID)
    (v : GoEntityUID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.slices ∗ (s ↦*{dq} xs : IProp GF) }}
      (App (App (Val #(functions slices.Contains
          [go.GoType.SliceType github_com.cedar_policy.cedar_go.types.EntityUID.ty,
            github_com.cedar_policy.cedar_go.types.EntityUID.ty])) (Val #s)) (Val #v))
    {{ (b : Bool), RET #b; (s ↦*{dq} xs : IProp GF) ∗ ⌜b = decide (v ∈ xs)⌝ }} := by
  wp_start as Hs
  wp_auto
  wp_apply (wp_slices_Index s dq xs v) $$ [Hs] as %r ⟨Hs, %hr⟩
  · iframe
  iapply HΦ
  iframe
  ipureintro
  by_cases h : v ∈ xs
  · simp [h, hr.mpr h]
  · have : ¬ (0 ≤ sint.Z r) := fun h' => h (hr.mp h')
    simp [h, this]

end contains

section covers
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [slices_sem : slices.Assumptions]

/--
An interface value's dynamic type is honest about what it holds. Go's type system gives this at
each of the six scope types; a Goose interface pairs a type with any value, so here it is said.
-/
def ScopeCoversTyped (g : GoInterface) : Prop :=
  (∀ v : val, g = interface.mkOk ScopeTypeAll.ty v → ∃ x : ScopeTypeAll, v = #x) ∧
  (∀ v : val, g = interface.mkOk ScopeTypeEq.ty v → ∃ x : ScopeTypeEq, v = #x) ∧
  (∀ v : val, g = interface.mkOk ScopeTypeIn.ty v → ∃ x : ScopeTypeIn, v = #x) ∧
  (∀ v : val, g = interface.mkOk ScopeTypeInSet.ty v → ∃ x : ScopeTypeInSet, v = #x) ∧
  (∀ v : val, g = interface.mkOk ScopeTypeIs.ty v → ∃ x : ScopeTypeIs, v = #x) ∧
  (∀ v : val, g = interface.mkOk ScopeTypeIsIn.ty v → ∃ x : ScopeTypeIsIn, v = #x)

/--
What `scopeCovers` answers (`snapshot.go:311-327`), by the scope's dynamic type: `all` covers
everything, `==` the one entity, `in` the entity or the parent, `in [...]` membership of the
list the scope's slice holds, `is` the type, `is … in` both, and anything else nothing.
-/
inductive ScopeCovers (id parent : GoEntityUID) (ents : List GoEntityUID) :
    GoInterface → Bool → Prop
  | all (x : ScopeTypeAll) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeAll.ty #x) true
  | eq (x : ScopeTypeEq) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeEq.ty #x) (decide (id = x.Entity'))
  | mem (x : ScopeTypeIn) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeIn.ty #x)
        (decide (id = x.Entity') || decide (parent = x.Entity'))
  | inSet (x : ScopeTypeInSet) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeInSet.ty #x) (decide (id ∈ ents))
  | is (x : ScopeTypeIs) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeIs.ty #x)
        (decide (id.Type' = x.Type'))
  | isMem (x : ScopeTypeIsIn) :
      ScopeCovers id parent ents (interface.mkOk ScopeTypeIsIn.ty #x)
        (decide (id.Type' = x.Type') &&
          (decide (id = x.Entity') || decide (parent = x.Entity')))
  | other (g : GoInterface)
      (h : ∀ (t : go.GoType) (v : val), g = interface.mkOk t v →
        t ≠ ScopeTypeAll.ty ∧ t ≠ ScopeTypeEq.ty ∧ t ≠ ScopeTypeIn.ty ∧
        t ≠ ScopeTypeInSet.ty ∧ t ≠ ScopeTypeIs.ty ∧ t ≠ ScopeTypeIsIn.ty) :
      ScopeCovers id parent ents g false

/- The four comparing cases, with the answer given as an equation, so a branch that has decided
the comparison can name its Boolean as the goal shows it. -/
theorem ScopeCovers.eq' {id parent : GoEntityUID} {ents : List GoEntityUID} (x : ScopeTypeEq)
    (b : Bool) (hb : b = decide (id = x.Entity')) :
    ScopeCovers id parent ents (interface.mkOk ScopeTypeEq.ty #x) b := hb ▸ ScopeCovers.eq x

theorem ScopeCovers.mem' {id parent : GoEntityUID} {ents : List GoEntityUID} (x : ScopeTypeIn)
    (b : Bool) (hb : b = (decide (id = x.Entity') || decide (parent = x.Entity'))) :
    ScopeCovers id parent ents (interface.mkOk ScopeTypeIn.ty #x) b := hb ▸ ScopeCovers.mem x

theorem ScopeCovers.is' {id parent : GoEntityUID} {ents : List GoEntityUID} (x : ScopeTypeIs)
    (b : Bool) (hb : b = decide (id.Type' = x.Type')) :
    ScopeCovers id parent ents (interface.mkOk ScopeTypeIs.ty #x) b := hb ▸ ScopeCovers.is x

theorem ScopeCovers.isMem' {id parent : GoEntityUID} {ents : List GoEntityUID}
    (x : ScopeTypeIsIn) (b : Bool)
    (hb : b = (decide (id.Type' = x.Type') &&
      (decide (id = x.Entity') || decide (parent = x.Entity')))) :
    ScopeCovers id parent ents (interface.mkOk ScopeTypeIsIn.ty #x) b := hb ▸ ScopeCovers.isMem x

theorem wp_scopeCovers (g : GoInterface) (id parent : GoEntityUID)
    (sl : GoSlice) (dq : DFrac) (ents : List GoEntityUID)
    (hg : ScopeCoversTyped g)
    (hsl : ∀ x : ScopeTypeInSet, g = interface.mkOk ScopeTypeInSet.ty #x → x.Entities' = sl) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.slices ∗ (sl ↦*{dq} ents : IProp GF) }}
      (App (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCovers))
        (Val #g)) (Val #id)) (Val #parent))
    {{ (b : Bool), RET #b;
        (sl ↦*{dq} ents : IProp GF) ∗ ⌜ScopeCovers id parent ents g b⌝ }} := by
  obtain ⟨hall, heq, hin, hinset, his, hisin⟩ := hg
  wp_start as Hsl
  cases g with
  | nil =>
    wp_auto
    iapply HΦ
    iframe
    ipureintro
    exact ScopeCovers.other _ (fun t v h => by cases h)
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht₁ : t = ScopeTypeAll.ty
    · subst ht₁
      obtain ⟨x, rfl⟩ := hall v rfl
      wp_auto
      iapply HΦ
      iframe
      ipureintro
      exact ScopeCovers.all _
    have hne₁ : t ≠ ScopeTypeAll.ty := ht₁
    by_cases ht₂ : t = ScopeTypeEq.ty
    · subst ht₂
      obtain ⟨x, rfl⟩ := heq v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      all_goals iapply HΦ
      all_goals iframe
      all_goals ipureintro
      all_goals exact ScopeCovers.eq' x _ (by simp_all [uidEq_iff'])
    have hne₂ : t ≠ ScopeTypeEq.ty := ht₂
    by_cases ht₃ : t = ScopeTypeIn.ty
    · subst ht₃
      obtain ⟨x, rfl⟩ := hin v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      all_goals iapply HΦ
      all_goals iframe
      all_goals ipureintro
      all_goals exact ScopeCovers.mem' x _ (by simp_all [uidEq_iff'])
    have hne₃ : t ≠ ScopeTypeIn.ty := ht₃
    by_cases ht₄ : t = ScopeTypeInSet.ty
    · subst ht₄
      obtain ⟨x, rfl⟩ := hinset v rfl
      have hents : x.Entities' = sl := hsl x rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, hne₃, ↓reduceIte, decide_false, decide_true])
      rw [hents]
      wp_apply (wp_slices_Contains sl dq ents id) $$ [Hsl] as %b ⟨Hsl, %hb⟩
      · iframe
      subst hb
      iapply HΦ
      iframe
      ipureintro
      exact ScopeCovers.inSet _
    have hne₄ : t ≠ ScopeTypeInSet.ty := ht₄
    by_cases ht₅ : t = ScopeTypeIs.ty
    · subst ht₅
      obtain ⟨x, rfl⟩ := his v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, hne₃, hne₄, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      all_goals iapply HΦ
      all_goals iframe
      all_goals ipureintro
      all_goals exact ScopeCovers.is' x _ (by simp_all)
    have hne₅ : t ≠ ScopeTypeIs.ty := ht₅
    by_cases ht₆ : t = ScopeTypeIsIn.ty
    · subst ht₆
      obtain ⟨x, rfl⟩ := hisin v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, hne₃, hne₄, hne₅, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      all_goals iapply HΦ
      all_goals iframe
      all_goals ipureintro
      all_goals exact ScopeCovers.isMem' x _ (by simp_all [uidEq_iff'])
    · repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, hne₃, hne₄, hne₅, ht₆, ↓reduceIte, decide_false]
        | wp_if_destruct)
      iapply HΦ
      iframe
      ipureintro
      refine ScopeCovers.other _ (fun t' v' h => ?_)
      cases h
      exact ⟨hne₁, hne₂, hne₃, hne₄, hne₅, ht₆⟩

end covers
end Perennial.CipherBridge
