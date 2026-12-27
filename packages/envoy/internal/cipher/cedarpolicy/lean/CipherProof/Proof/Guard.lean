/-
The guard of the view loop, on Go values alone. The three `wp_scopeCanMatch*` triples that speak of
Cedar need a one-segment type name and a Cedar counterpart for the entity asked about. The loop
asks at every key of the map, where neither is known, so this one needs nothing of the entity.
-/

module

public import CipherProof.Proof.Bridge
public import CipherProof.Proof.Compile

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section guard
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

/-- `intoVal` is injective on `ScopeTypeEq`, through its `Entity` field, as it is on the keys. -/
theorem scopeTypeEq_inj {hlc : HasLC} {GF : BundledGFunctors} [HeapGS hlc GF] [go.Semantics]
    [github_com.cedar_policy.cedar_go.types.Assumptions]
    [github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
    (a b : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq)
    (heq : (#a : val) = #b) : a.Entity' = b.Entity' := by
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  have getField {f : GoString} (v : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq)
      (w : GoEntityUID)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.underlying f) #v
        (Val #w)) := h.isGoStep_det_internal.isGoStep_pure_det
  have ha := getField a a.Entity'
    (github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.TypeAssumptions.get_Entity a)
  have hb := getField b b.Entity'
    (github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.TypeAssumptions.get_Entity b)
  rw [heq, hb] at ha
  have h : Val #(a.Entity') = Val #(b.Entity') := (congrFun ha (Val #(b.Entity'))).mp rfl
  exact go.intoVal_inj (Expr.Val.inj h)

/-- An interface value whose dynamic type is `ScopeTypeEq` holds a `ScopeTypeEq`. Go's type system
gives this; a Goose interface pairs a type with any value, so here it has to be said. -/
def ScopeTyped (g : GoInterface) : Prop :=
  ∀ v : val, g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty v →
    ∃ e, v = #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e)

/-- `scopeCanMatch` answers `GoScopeKeeps`, for every well-typed scope and every entity. -/
theorem wp_scopeCanMatch_go (g : GoInterface) (ge : GoEntityUID) (hg : ScopeTyped g) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #g)) (Val #ge))
    {{ (r : Bool), RET #r; ⌜r = true ↔ GoScopeKeeps g ge⌝ }} := by
  iintro %Φ Hpre HΦ
  cases g with
  | nil =>
    iapply (wp_scopeCanMatch_nil ge) $$ Hpre
    iintro !> %r %hr
    iapply HΦ
    ipureintro
    exact iff_of_true hr (GoScopeKeeps.nil ge)
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht : t = github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
    · subst ht
      obtain ⟨e, rfl⟩ := hg v rfl
      iapply (wp_scopeCanMatch_eq e ge) $$ Hpre
      iintro !> %r %hr
      iapply HΦ
      ipureintro
      subst hr
      refine Iff.trans ?_ (GoScopeKeeps.eq_iff e ge).symm
      obtain ⟨t₁, i₁⟩ := e
      obtain ⟨t₂, i₂⟩ := ge
      simp only [Bool.and_eq_true, decide_eq_true_eq]
      constructor
      · rintro ⟨rfl, rfl⟩
        rfl
      · intro h
        have he := scopeTypeEq_inj (hlc := hlc) (GF := GF) _ _ h
        simpa using he
    · iapply (wp_scopeCanMatch_other t v ge ht) $$ Hpre
      iintro !> %r %hr
      iapply HΦ
      ipureintro
      exact iff_of_true hr (GoScopeKeeps.of_ne ge ht)

end guard

end Perennial.CipherBridge

