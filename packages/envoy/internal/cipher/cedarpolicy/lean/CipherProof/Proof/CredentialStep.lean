/-
One pass of the loop of `compile` over a revision's credentials. The loop is not proved here.
-/

module

public import CipherProof.Proof.CredentialBody
public import CipherProof.Proof.Bridge

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.internal.cipher.cedarpolicy
open github_com.sjawhar.envoy.internal.cipher.policyrev

section body
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/--
One iteration of the credential loop, for a row whose kind is not `github-app`: the row goes
into `credentials` and no view is made.

The row's name is not empty and is not already a key, so the early return at `snapshot.go:45`
is not taken. That branch calls `fmt.Errorf` with `%d` and `%q`, which nothing proves yet, and
it is kept out by those two hypotheses rather than by an assumption about `Errorf`.

`compile`'s three result cells are held and given back unchanged: only the early return writes
them, and this run does not take it. The profile loop's step has the same three.
-/
theorem wp_credential_body_notApp_freshName
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : CredentialRow) (v0 : Loc) (v1 : GoMap)
    (v2 : GoInterface) (names : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqv : DFrac) (j : w64) (Φ : val → IProp GF)
    (hkind : row.Attributes'.Kind' ≠ go!"github-app")
    (hname : row.Name' ≠ go!"")
    (hfresh : names !! row.Name' = none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.credentials' (DFrac.own 1) names ∗
        ownMap cv.resourceViews' dqv V) -∗
      ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.credentials' (DFrac.own 1) (<[row.Name' := row]> names) ∗
        ownMap cv.resourceViews' dqv V : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, Hviews⟩ HΦ
  unfold credentialBody credentialBodyExpr credentialBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string CredentialRow.ty cv.credentials' names row.Name'
    (DFrac.own 1) $$ [Hcred] as Hcred
  · iframe
  rw [hfresh]
  wp_auto
  wp_if_destruct
  · exact absurd (by simpa using Hif) hname
  wp_apply wp_mapInsert go.string cv.credentials' names row.Name' row $$ [Hcred] as Hcred
  · iframe
  wp_if_destruct
  · exact absurd (by simpa using Hif) hkind
  · iapply HΦ
    iframe

end body

end Perennial.CipherBridge
