/-
`scopedEntity`: the entity a scope names, on its translated body. `compile` passes it the principal
scope of each row to decide which group a policy names.
-/

module

public import CipherProof.Proof.Guard

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section scopedEntity
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

/-- `ScopeTyped`, for each of the three scope types that hold an entity. -/
def ScopeNodeTyped (g : GoInterface) : Prop :=
  ScopeTyped g ∧
  (∀ v : val, g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty v →
    ∃ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn, v = #x) ∧
  (∀ v : val, g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty v →
    ∃ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn, v = #x)

/-- The entity a scope names: the one an `==`, an `in` or an `is … in` scope holds, and the empty
entity for every other scope. -/
inductive ScopeEntity : GoInterface → GoEntityUID → Prop
  | eq (x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq) :
      ScopeEntity (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty #x) x.Entity'
  | mem (x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn) :
      ScopeEntity (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty #x) x.Entity'
  | isMem (x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn) :
      ScopeEntity (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty #x) x.Entity'
  | other (g : GoInterface)
      (h : ∀ (t : go.GoType) (v : val), g = interface.mkOk t v →
        t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty ∧
        t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty ∧
        t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty) :
      ScopeEntity g (zero_val GoEntityUID)

theorem wp_scopedEntity (g : GoInterface) (hg : ScopeNodeTyped g) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopedEntity)) (Val #g))
    {{ (e : GoEntityUID), RET #e; ⌜ScopeEntity g e⌝ }} := by
  obtain ⟨h₁, h₂, h₃⟩ := hg
  wp_start
  cases g with
  | nil =>
    wp_auto
    iapply HΦ
    ipureintro
    exact ScopeEntity.other _ (fun t v h => by cases h)
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht₁ : t = github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
    · subst ht₁
      obtain ⟨e, rfl⟩ := h₁ v rfl
      wp_auto
      iapply HΦ
      ipureintro
      exact ScopeEntity.eq _
    have hne₁ : t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty := ht₁
    by_cases ht₂ : t = github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
    · subst ht₂
      obtain ⟨x, rfl⟩ := h₂ v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      iapply HΦ
      ipureintro
      exact ScopeEntity.mem _
    have hne₂ : t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty := ht₂
    by_cases ht₃ : t = github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
    · subst ht₃
      obtain ⟨x, rfl⟩ := h₃ v rfl
      repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      iapply HΦ
      ipureintro
      exact ScopeEntity.isMem _
    · repeat' (first
        | wp_auto
        | simp only [hne₁, hne₂, ht₃, ↓reduceIte, decide_false]
        | wp_if_destruct)
      iapply HΦ
      ipureintro
      refine ScopeEntity.other _ (fun t' v' h => ?_)
      cases h
      exact ⟨hne₁, hne₂, ht₃⟩

end scopedEntity

end Perennial.CipherBridge

