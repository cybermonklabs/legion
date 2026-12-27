/-
One pass of the loop of `compile` over a revision's credentials, for a row that `compile` refuses: its
name is empty, or an earlier row has it. `herr` is a premise about `fmt.Errorf`, which
`Proof/ErrorfRows.lean` proves.
-/
module

public import CipherProof.Proof.CredentialLoop

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section err
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- `fmt.Errorf(format, xs...)` returns an error that is not nil. The theorems named `errorf_` in
`Proof/ErrorfRows.lean` and `Proof/ErrorfPolicy.lean` prove it at each format and arguments that `compile` uses. -/
def ErrorfIsError (format : GoString) (xs : List GoInterface) : Prop :=
  ∀ sl : GoSlice,
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ (sl ↦* xs : IProp GF) }}
      (App (App (Val #(functions fmt.Errorf [])) (Val #format)) (Val #sl))
    {{ (e : GoInterfaceOk), RET #(interface.ok e); (True : IProp GF) }}

/--
The row the credential loop refuses: its name is empty, or a row already seen has it. The body
takes the early return at `snapshot.go:47`, writes `compile`'s three result cells and returns.

Neither map is touched, so the loop's invariant survives this row — what does not survive is the
loop, which ends here.
-/
theorem wp_credential_body_error
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc)
    (cv : Compiled) (rev : w64) (old row : CredentialRow) (v0 : Loc) (v1 : GoMap)
    (v2 : GoInterface) (names : GMap GoString CredentialRow) (V : GMap GoResourceKey Loc)
    (dqv : DFrac) (j : w64) (Φ : val → IProp GF)
    (hbad : names !! row.Name' ≠ none ∨ row.Name' = go!"")
    (herr : ErrorfIsError (GF := GF)
      go!"revision %d: invalid or duplicate credential name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #row.Name']) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
        res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.credentials' (DFrac.own 1) names ∗
        ownMap cv.resourceViews' dqv V) -∗
      (∀ e : GoInterfaceOk, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗ res2 ↦ (interface.ok e) ∗
        ownMap cv.credentials' (DFrac.own 1) names ∗
        ownMap cv.resourceViews' dqv V : IProp GF) -∗ Φ (returnVal #()))) -∗
      WP (App (App (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, #Hfmt, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, Hviews⟩ HΦ
  unfold credentialBody credentialBodyExpr credentialBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 go.string CredentialRow.ty cv.credentials' names row.Name'
    (DFrac.own 1) $$ [Hcred] as Hcred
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
  · have hlook : ¬ (names !! row.Name').isSome = true := Hif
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

end err

end Perennial.CipherBridge
