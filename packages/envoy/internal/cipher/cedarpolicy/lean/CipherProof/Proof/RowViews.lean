/-
The view loop of `compile` in the terms of `CompileRetainsExactly`: if every view retained exactly
the policies the Go keeps before the row, it does after the row, with the row's policy counted.
-/

module

public import CipherProof.Proof.Loop
public import CipherProof.Proof.Rows

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section rowViews
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- One row through the view loop. `hnew` is the duplicate check `compile` makes before it parses
the row. `scopesOf` gives the action and resource scopes of a stored policy, and the two premises
on it say that their dynamic types are honest. -/
theorem wp_compile_view_loop_retains (mref : Loc) (views : GMap GoResourceKey Loc) (dq : DFrac)
    (before : GoResourceKey → GMap GoPolicyID Loc) (scopesOf : Loc → GoInterface × GoInterface)
    (policies : GMap GoPolicyID Loc)
    (view_ptr key_ptr p_ptr id_ptr tl : Loc)
    (pv : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy) (id : GoPolicyID)
    (hnew : policies !! id = none)
    (hbefore : ∀ k, (views !! k).isSome → RetainsExactlyGo k scopesOf policies (before k))
    (h₁ : ScopeTyped (scopesOf pv.cedar').1) (h₂ : ScopeTyped (scopesOf pv.cedar').2)
    (Φ : val → IProp GF) :
    ⊢ (ownMap mref dq views ∗ ownViews views before ∗
        bodyOwns view_ptr key_ptr p_ptr id_ptr tl pv id (scopesOf pv.cedar')) -∗
      ((ownMap mref dq views ∗
          bodyOwns view_ptr key_ptr p_ptr id_ptr tl pv id (scopesOf pv.cedar') ∗
          ∃ after : GoResourceKey → GMap GoPolicyID Loc, ownViews views after ∗
            ⌜∀ k, (views !! k).isSome →
              RetainsExactlyGo k scopesOf (<[id := pv.cedar']> policies) (after k)⌝) -∗
        Φ executeVal) -∗
      WP (App (App (Val (map.forRange
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty
        github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Val #mref))
        (Val #(viewBody view_ptr key_ptr p_ptr id_ptr))) {{ Φ }} := by
  iintro Hpre HΦ
  iapply (wp_compile_view_loop mref views dq before (scopesOf pv.cedar') view_ptr key_ptr p_ptr
    id_ptr tl pv id h₁ h₂ Φ) $$ Hpre
  iintro ⟨Hm, Hbody, ⟨%inner, Hviews, %hstep⟩⟩
  iapply HΦ
  isplitl [Hm]
  · iexact Hm
  isplitl [Hbody]
  · iexact Hbody
  iexists inner
  isplitl [Hviews]
  · iexact Hviews
  ipureintro
  intro k hk
  exact retains_step hnew (hbefore k hk) (hstep k hk)

end rowViews

end Perennial.CipherBridge
