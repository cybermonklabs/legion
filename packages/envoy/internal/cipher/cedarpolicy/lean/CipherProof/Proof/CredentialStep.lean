/-
One pass of the loop of `compile` over a revision's credentials, for a row whose name is not empty and not
in the map yet: when it is a GitHub App, and when it is not. The loop is not proved here.
-/

module

public import CipherProof.Proof.CredentialBody
public import CipherProof.Proof.Bridge
public import CipherProof.Proof.Body
public import CipherProof.Proof.Small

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

/-- `cedar.PolicyID` is an alias of `types.PolicyID`, so the representation of the one is the
representation of the other. Proved across `policyID_ty_eq`, not assumed. -/
instance typeRepr_policyID :
    TypeRepr github_com.cedar_policy.cedar_go.PolicyID.ty GoPolicyID :=
  policyID_ty_eq ▸ inferInstance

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


/--
The same iteration for a row whose kind **is** `github-app`: the row goes into `credentials`
and a fresh, empty view is made for `Action::"use"` on `Credential::name`.

The two conditions are the same as above and for the same reason: the name is not empty and is
not already a key, so the early return at `snapshot.go:45` is not taken, and nothing here needs
a spec for `fmt.Errorf`. A repeated name is not covered by this theorem.

The new view's address is existential: `make` gives a fresh one, and `credKey_inj` is what says
no earlier credential row has that key.
-/
theorem wp_credential_body_app_freshName
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : CredentialRow) (v0 : Loc) (v1 : GoMap)
    (v2 : GoInterface) (names : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (j : w64) (Φ : val → IProp GF)
    (hkind : row.Attributes'.Kind' = go!"github-app")
    (hname : row.Name' ≠ go!"")
    (hfresh : names !! row.Name' = none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.credentials' (DFrac.own 1) names ∗
        ownMap cv.resourceViews' (DFrac.own 1) V) -∗
      (∀ view : Loc, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.credentials' (DFrac.own 1) (<[row.Name' := row]> names) ∗
        ownMap cv.resourceViews' (DFrac.own 1) (<[credKey row.Name' := view]> V) ∗
        (view ↦$ (∅ : GMap GoPolicyID Loc)) : IProp GF) -∗ Φ executeVal)) -∗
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
  · wp_apply (wp_map_make1 github_com.cedar_policy.cedar_go.PolicyID.ty
      (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)) as %view Hview
    haveI : go.IntoValInj GoResourceKey := intoValInj_resourceKey (hlc := hlc) (GF := GF)
    wp_apply wp_uid go!"Action" go!"use"
    wp_apply wp_uid go!"Credential" row.Name'
    simp only [credKey]
    wp_apply wp_mapInsert resourceKey.ty cv.resourceViews' V
      (⟨github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" go!"use",
        github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Credential" row.Name'⟩ :
        GoResourceKey) view $$ [Hviews] as Hviews
    · iframe
    iapply HΦ
    iframe
  · exact absurd hkind (by simpa using Hif)

end body

end Perennial.CipherBridge

