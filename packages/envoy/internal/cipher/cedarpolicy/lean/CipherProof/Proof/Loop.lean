/- The view loop of `compile`, joined to its body. -/
module

public import CipherProof.Proof.Body

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section join
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The view loop of `compile` for one row, with the translated body: afterwards each stored view
holds the row's policy exactly where `GoKeeps` holds. `htree` is the one hypothesis left. -/
theorem wp_compile_view_loop (mref : Loc) (views : GMap GoResourceKey Loc) (dq : DFrac)
    (before : GoResourceKey → GMap GoPolicyID Loc) (scopes : GoInterface × GoInterface)
    (view_ptr key_ptr p_ptr id_ptr tl pol : Loc) (id : GoPolicyID) (T : IProp GF)
    (h₁ : ScopeTyped scopes.1) (h₂ : ScopeTyped scopes.2)
    (htree : ∀ Ψ : val → IProp GF, ⊢ T -∗ (T -∗ Ψ #tl) -∗
      WP (App (Val #(methods github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Policy.ty.PointerType
        go!"tree" #p_ptr)) (Val #())) {{ Ψ }})
    (Φ : val → IProp GF) :
    ⊢ (ownMap mref dq views ∗ ownViews views before ∗
        bodyOwns view_ptr key_ptr p_ptr id_ptr tl pol id scopes T) -∗
      ((ownMap mref dq views ∗ bodyOwns view_ptr key_ptr p_ptr id_ptr tl pol id scopes T ∗
          ∃ inner : GoResourceKey → GMap GoPolicyID Loc, ownViews views inner ∗
            ⌜∀ k, (views !! k).isSome →
              viewStepped k scopes id pol (inner k) (before k)⌝) -∗ Φ executeVal) -∗
      WP (App (App (Val (map.forRange
        github_com.sjawhar.envoy.internal.cipher.cedarpolicy.resourceKey.ty
        github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Val #mref))
        (Val #(viewBody view_ptr key_ptr p_ptr id_ptr))) {{ Φ }} :=
  wp_view_loop mref views dq before scopes id pol (viewBody view_ptr key_ptr p_ptr id_ptr)
    (bodyOwns view_ptr key_ptr p_ptr id_ptr tl pol id scopes T)
    (fun k v m Q Ψ _ => wp_view_body view_ptr key_ptr p_ptr id_ptr tl pol id scopes T h₁ h₂ htree
      k v m Q Ψ) Φ

end join

end Perennial.CipherBridge

