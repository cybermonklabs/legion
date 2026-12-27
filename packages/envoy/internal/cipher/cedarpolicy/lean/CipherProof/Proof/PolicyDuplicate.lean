/-
One pass of the loop of `compile` over a revision's policies, for a row whose id an earlier row has: the
error return at `snapshot.go:80`. `compile` reaches it before it parses the row, so nothing is assumed of
`ParsePolicy`.
-/
module

public import CipherProof.Proof.PolicyBody

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section dup
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The three result cells hold nil, nil and an error, and the stored policies are as they were. The limits
and `rememberGroup` are not read, so nothing is asked of their cells. -/
theorem wp_policy_body_error_duplicate
    (c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (old row : PolicyRow) (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (policies : GMap GoPolicyID Loc)
    (dq : DFrac) (j : w64) (Φ : val → IProp GF) (hdup : policies !! row.ID' ≠ none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗ res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.policies' dq policies) -∗
      (∀ e : GoInterfaceOk, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗ res2 ↦ (interface.ok e) ∗
        ownMap cv.policies' dq policies : IProp GF) -∗ Φ (returnVal #()))) -∗
      WP (App (App (Val #(policyBody c_ptr row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, #Hfmt, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hpol⟩ HΦ
  unfold policyBody policyBodyExpr policyBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 github_com.cedar_policy.cedar_go.PolicyID.ty
    (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty) cv.policies' policies row.ID' dq
    $$ [Hpol] as Hpol
  · iframe
  wp_if_destruct
  · wp_apply wp_slice_literal (V := GoInterface)
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.ID']
    isplitr
    · ipureintro; rfl
    iintro %sl ⟨Hsl, -⟩
    wp_auto
    wp_apply (errorf_policy_id rev row.ID' _) $$ [Hsl] as %e -
    · iframe
    iapply HΦ
    iframe
  · exfalso
    exact hdup (by simpa using Hif)

end dup

end Perennial.CipherBridge
