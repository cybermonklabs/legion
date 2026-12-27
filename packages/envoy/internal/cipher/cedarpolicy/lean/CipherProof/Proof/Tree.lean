module

public import CipherProof.Proof.Compile
public import CipherProof.Proof.Bridge

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section ast
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- `(*cedar.Policy).AST` reads the `ast` field of the policy at `q` and returns it. -/
theorem wp_Policy_AST (q astp : Loc) (dq : DFrac) (Φ : val → IProp GF) :
    ⊢ (structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" q ↦{dq} astp) -∗
      ((structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" q ↦{dq} astp) -∗
        Φ #astp) -∗
      WP (App (Val #(methods github_com.cedar_policy.cedar_go.Policy.ty.PointerType
        go!"AST" #q)) (Val #())) {{ Φ }} := by
  iintro Hast HΦ
  wp_method_call
  wp_call
  wp_auto
  wp_end

/--
`(*cedarpolicy.Policy).tree` returns the `x/exp/ast` policy of the Go policy at `p_ptr`: the
wrapper loads the whole struct, `AST` reads its `cedar` policy's `ast` field, and the pointer
conversion is the identity on the address.

`T` is the points-to of the struct at `p_ptr` and of the `ast` field of the cedar policy it
holds; both are given back.
-/
theorem wp_Policy_tree (p_ptr : Loc)
    (pv : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy) (astp : Loc)
    (dq dq' : DFrac) (Ψ : val → IProp GF) :
    ⊢ ((p_ptr ↦{dq} pv : IProp GF) ∗
        structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦{dq'} astp) -∗
      (((p_ptr ↦{dq} pv : IProp GF) ∗
        structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦{dq'} astp) -∗
        Ψ #astp) -∗
      WP (App (Val #(methods
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy.ty.PointerType
        go!"tree" #p_ptr)) (Val #())) {{ Ψ }} := by
  iintro Hpre HΦ
  icases Hpre with ⟨Hp, Hast⟩
  wp_method_call
  wp_call
  wp_auto
  wp_method_call
  wp_call
  wp_auto
  wp_apply (wp_Policy_AST pv.cedar' astp dq') $$ [Hast] as Hast'
  · iframe
  wp_end

end ast

end Perennial.CipherBridge
