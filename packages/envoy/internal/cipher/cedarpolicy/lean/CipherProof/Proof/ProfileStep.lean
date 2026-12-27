/-
One pass of the loop of `compile` over a revision's profiles (`snapshot.go:53-68`), in its four cases: the
name is empty or taken, the credential is missing, the row is kept, and the row is kept and gets a view.
`herr` is a premise about `fmt.Errorf`, which `Proof/ErrorfRows.lean` proves.
-/
module

public import CipherProof.Proof.ProfileBody
public import CipherProof.Proof.CredentialError

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section prof
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The action a profile row's view is keyed by (`snapshot.go:62-65`): `app-operation` when the
row binds an app, `use` when it does not. -/
def profAction (row : ProfileRow) : GoString :=
  if row.BindingAppID' = go!"" then go!"use" else go!"app-operation"

/--
The profile row refused by the first test (`snapshot.go:54`): its name is empty, or `profiles`
already holds it. The body returns the error of `:55`, and neither map is written.
-/
theorem wp_profile_body_error_name
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : ProfileRow) (v0 : Loc) (v1 : GoMap)
    (v2 : GoInterface) (profs : GMap GoString ProfileRow)
    (creds : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqp dqc dqv : DFrac) (j : w64) (Φ : val → IProp GF)
    (hbad : profs !! row.Name' ≠ none ∨ row.Name' = go!"")
    (herr : ErrorfIsError (GF := GF)
      go!"revision %d: invalid or duplicate profile name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name']) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' dqp profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V) -∗
      (∀ e : GoInterfaceOk, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗ res2 ↦ (interface.ok e) ∗
        ownMap cv.profiles' dqp profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V : IProp GF) -∗ Φ (returnVal #()))) -∗
      WP (App (App (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, #Hfmt, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, Hviews⟩ HΦ
  unfold profileBody profileBodyExpr profileBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string ProfileRow.ty cv.profiles' profs row.Name' dqp $$
    [Hprof] as Hprof
  · iframe
  wp_if_destruct
  · wp_apply wp_slice_literal (V := GoInterface)
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name']
    isplitr
    · ipureintro; rfl
    iintro %sl ⟨Hsl, -⟩
    wp_auto
    wp_apply (herr _) $$ [Hsl] as %e -
    · iframe
    iapply HΦ
    iframe
  · have hlook : ¬ (profs !! row.Name').isSome = true := Hif
    wp_if_destruct
    · wp_apply wp_slice_literal (V := GoInterface)
        [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name']
      isplitr
      · ipureintro; rfl
      iintro %sl ⟨Hsl, -⟩
      wp_auto
      wp_apply (herr _) $$ [Hsl] as %e -
      · iframe
      iapply HΦ
      iframe
    · exfalso
      rcases hbad with h | h
      · exact h (by simpa using hlook)
      · exact Hif (by simp [h])

/--
The profile row whose credential is not in `credentials` (`snapshot.go:57`): the body returns
the error of `:58`. The name passed the first test, so neither map is written here either.
-/
theorem wp_profile_body_error_noCredential
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : ProfileRow) (v0 : Loc) (v1 : GoMap)
    (v2 : GoInterface) (profs : GMap GoString ProfileRow)
    (creds : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqp dqc dqv : DFrac) (j : w64) (Φ : val → IProp GF)
    (hname : row.Name' ≠ go!"")
    (hfresh : profs !! row.Name' = none)
    (hmissing : creds !! row.Credential' = none)
    (herr : ErrorfIsError (GF := GF)
      go!"revision %d: profile %q has no credential %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name',
        interface.mkOk go.string #row.Credential']) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' dqp profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V) -∗
      (∀ e : GoInterfaceOk, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗ res2 ↦ (interface.ok e) ∗
        ownMap cv.profiles' dqp profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V : IProp GF) -∗ Φ (returnVal #()))) -∗
      WP (App (App (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, #Hfmt, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, Hviews⟩ HΦ
  unfold profileBody profileBodyExpr profileBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string ProfileRow.ty cv.profiles' profs row.Name' dqp $$
    [Hprof] as Hprof
  · iframe
  rw [hfresh]
  wp_auto
  wp_if_destruct
  · exact absurd (by simpa using Hif) hname
  wp_apply wp_map_lookup2 go.string CredentialRow.ty cv.credentials' creds row.Credential' dqc $$
    [Hcred] as Hcred
  · iframe
  rw [hmissing]
  wp_auto
  wp_apply wp_slice_literal (V := GoInterface)
    [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name',
      interface.mkOk go.string #row.Credential']
  isplitr
  · ipureintro; rfl
  iintro %sl ⟨Hsl, -⟩
  wp_auto
  wp_apply (herr _) $$ [Hsl] as %e -
  · iframe
  iapply HΦ
  iframe

/--
One iteration of the profile loop for a row that is kept and whose credential's kind is not
`github-app`: the row goes into `profiles` and no view is made.
-/
theorem wp_profile_body_notApp
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : ProfileRow) (crow : CredentialRow) (v0 : Loc)
    (v1 : GoMap) (v2 : GoInterface) (profs : GMap GoString ProfileRow)
    (creds : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqc dqv : DFrac) (j : w64) (Φ : val → IProp GF)
    (hname : row.Name' ≠ go!"")
    (hfresh : profs !! row.Name' = none)
    (hcrow : creds !! row.Credential' = some crow)
    (hkind : crow.Attributes'.Kind' ≠ go!"github-app") :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' (DFrac.own 1) profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V) -∗
      ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' (DFrac.own 1) (<[row.Name' := row]> profs) ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' dqv V : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, Hviews⟩ HΦ
  unfold profileBody profileBodyExpr profileBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string ProfileRow.ty cv.profiles' profs row.Name' (DFrac.own 1) $$
    [Hprof] as Hprof
  · iframe
  rw [hfresh]
  wp_auto
  wp_if_destruct
  · exact absurd (by simpa using Hif) hname
  wp_apply wp_map_lookup2 go.string CredentialRow.ty cv.credentials' creds row.Credential' dqc $$
    [Hcred] as Hcred
  · iframe
  rw [hcrow]
  wp_if_destruct
  all_goals first
    | (exfalso; exact absurd rfl Hif)
    | skip
  wp_apply wp_mapInsert go.string cv.profiles' profs row.Name' row $$ [Hprof] as Hprof
  · iframe
  wp_apply wp_map_lookup1 go.string CredentialRow.ty cv.credentials' creds row.Credential' dqc $$
    [Hcred] as Hcred
  · iframe
  rw [hcrow]
  simp only [Option.getD_some]
  wp_if_destruct
  · exact absurd (by simpa using Hif) hkind
  · iapply HΦ
    iframe

/--
One iteration of the profile loop for a kept row whose credential **is** a GitHub App: the row
goes into `profiles` and a fresh, empty view is made for `profAction row` on `Profile::name`.
-/
theorem wp_profile_body_app
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : ProfileRow) (crow : CredentialRow) (v0 : Loc)
    (v1 : GoMap) (v2 : GoInterface) (profs : GMap GoString ProfileRow)
    (creds : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqc : DFrac) (j : w64) (Φ : val → IProp GF)
    (hname : row.Name' ≠ go!"")
    (hfresh : profs !! row.Name' = none)
    (hcrow : creds !! row.Credential' = some crow)
    (hkind : crow.Attributes'.Kind' = go!"github-app") :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' (DFrac.own 1) profs ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' (DFrac.own 1) V) -∗
      (∀ view : Loc, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.profiles' (DFrac.own 1) (<[row.Name' := row]> profs) ∗
        ownMap cv.credentials' dqc creds ∗
        ownMap cv.resourceViews' (DFrac.own 1)
          (<[profKey (profAction row) row.Name' := view]> V) ∗
        (view ↦$ (∅ : GMap GoPolicyID Loc)) : IProp GF) -∗ Φ executeVal)) -∗
      WP (App (App (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, Hviews⟩ HΦ
  unfold profileBody profileBodyExpr profileBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string ProfileRow.ty cv.profiles' profs row.Name' (DFrac.own 1) $$
    [Hprof] as Hprof
  · iframe
  rw [hfresh]
  wp_auto
  wp_if_destruct
  · exact absurd (by simpa using Hif) hname
  wp_apply wp_map_lookup2 go.string CredentialRow.ty cv.credentials' creds row.Credential' dqc $$
    [Hcred] as Hcred
  · iframe
  rw [hcrow]
  wp_if_destruct
  all_goals first
    | (exfalso; exact absurd rfl Hif)
    | skip
  wp_apply wp_mapInsert go.string cv.profiles' profs row.Name' row $$ [Hprof] as Hprof
  · iframe
  wp_apply wp_map_lookup1 go.string CredentialRow.ty cv.credentials' creds row.Credential' dqc $$
    [Hcred] as Hcred
  · iframe
  rw [hcrow]
  simp only [Option.getD_some]
  wp_if_destruct
  · haveI : go.IntoValInj GoResourceKey := intoValInj_resourceKey (hlc := hlc) (GF := GF)
    wp_if_destruct
    · have haction : profAction row = go!"use" := by
        simp only [profAction, if_pos Hif]
      wp_apply (wp_map_make1 github_com.cedar_policy.cedar_go.PolicyID.ty
        (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)) as %view Hview
      wp_apply wp_uid go!"Action" go!"use"
      wp_apply wp_uid go!"Profile" row.Name'
      rw [haction]
      simp only [profKey]
      wp_apply wp_mapInsert resourceKey.ty cv.resourceViews' V
        (⟨github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" go!"use",
          github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Profile" row.Name'⟩ :
          GoResourceKey) view $$ [Hviews] as Hviews
      · iframe
      iapply HΦ
      iframe
    · have haction : profAction row = go!"app-operation" := by
        simp only [profAction, if_neg Hif]
      wp_apply (wp_map_make1 github_com.cedar_policy.cedar_go.PolicyID.ty
        (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)) as %view Hview
      wp_apply wp_uid go!"Action" go!"app-operation"
      wp_apply wp_uid go!"Profile" row.Name'
      rw [haction]
      simp only [profKey]
      wp_apply wp_mapInsert resourceKey.ty cv.resourceViews' V
        (⟨github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" go!"app-operation",
          github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Profile" row.Name'⟩ :
          GoResourceKey) view $$ [Hviews] as Hviews
      · iframe
      iapply HΦ
      iframe
  · exact absurd hkind (by simpa using Hif)

end prof

end Perennial.CipherBridge
