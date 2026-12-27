/-
The loop of `compile` over a revision's credentials, for every list of rows: it keeps them all, or it
returns an error at the first row whose name is empty or repeats an earlier one. `herr` is a premise
about `fmt.Errorf` that nothing in this project discharges yet, so no claim list names the theorem.
-/
module

public import CipherProof.Proof.CredentialError

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.internal.cipher.cedarpolicy
open github_com.sjawhar.envoy.internal.cipher.policyrev

section pure
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]

/-- The row the loop refuses: an empty name, or a name a row already seen has. These are the two
tests of `snapshot.go:45`, read off the rows rather than off the map. -/
def credRowBad (rows : List CredentialRow) (n : Nat) (row : CredentialRow) : Prop :=
  row.Name' = go!"" ∨ ∃ q ∈ rows.take n, q.Name' = row.Name'

/-- No row among the first `n` was refused. -/
def credPrefixOk (rows : List CredentialRow) (n : Nat) : Prop :=
  ∀ (m : Nat) (r : CredentialRow), m < n → rows[m]? = some r → ¬ credRowBad rows m r

theorem credPrefixOk_step {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    (hrow : rows[n]? = some row) (hok : credPrefixOk rows n)
    (hgood : ¬ credRowBad rows n row) : credPrefixOk rows (n + 1) := by
  intro m r hm hmr
  by_cases h : m < n
  · exact hok m r h hmr
  · have hmn : m = n := by omega
    subst hmn
    have hr : r = row := by simpa using hmr.symm.trans hrow
    subst hr
    exact hgood

end pure

section loop
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/--
What the loop holds after `n` rows when no row was refused: `credLoopInv`, `fmt`'s package fact,
the record that the prefix was good, and the continuation to take when a row **is** refused.

That continuation travels inside the invariant because `wp_slice_for_range` hands the body's step
nothing else: the step is a Lean entailment out of `P n`, so a caller's wand is not in scope there.
-/
def credLoopInvAny (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled)
    (rev : w64) (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (names₀ : GMap GoString CredentialRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (dq : DFrac) (Φ : val → IProp GF)
    (rows : List CredentialRow) (n : Nat) : IProp GF :=
  iprop(credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
      rows n ∗
    isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
    ⌜credPrefixOk rows n⌝ ∗
    (∀ (e : GoInterfaceOk) (m : Nat) (r : CredentialRow),
      ⌜rows[m]? = some r ∧ credRowBad rows m r⌝ -∗
      credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev null map.nil
        (interface.ok e) names₀ V₀ rows m -∗
      (sl ↦*{dq} rows : IProp GF) -∗ Φ (returnVal #())))

/--
The credential loop of `compile` (`snapshot.go:44-52`) over **any** list of rows.

Either every row is kept, and the loop falls out of its last iteration with `credPrefixOk` — no
name empty, and no name a row before it has — or the first row that fails one of those two tests
takes the early return at `snapshot.go:46`, and the loop ends in `Φ (returnVal #())` through the
continuation the invariant carries. The three conditions left are conditions on the maps the loop
starts from and on `fmt.Errorf`, not on the rows.
-/
theorem wp_credential_loop_any
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (names₀ : GMap GoString CredentialRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (rows : List CredentialRow) (dq : DFrac) (Φ : val → IProp GF)
    (hnew : ∀ r ∈ rows, names₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (credKey r.Name') = none)
    (herr : ∀ r ∈ rows, ErrorfIsError (GF := GF)
      go!"revision %d: invalid or duplicate credential name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #r.Name']) :
    ⊢ (sl ↦*{dq} rows : IProp GF) -∗
      credLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
        sl dq Φ rows 0 -∗
      (credLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
          sl dq Φ rows rows.length -∗ (sl ↦*{dq} rows : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange CredentialRow.ty)) (Val #sl))
        (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2))) {{ Φ }} := by
  iintro Hsl HP HΦ
  iapply (wp_slice_for_range sl rows dq
    (credLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
      sl dq Φ rows)
    #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2) Φ (isPanic_intoVal _) ?_)
      $$ Hsl HP HΦ
  intro j row hj hrow
  have hmem : row ∈ rows := List.mem_of_getElem? hrow
  iintro Hinv
  simp only [credLoopInvAny, credLoopInv]
  icases Hinv with ⟨⟨%old, %names, %V, #Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred,
    HVmap, Hviews, ⟨%Hnames, %HV⟩⟩, #Hfmt, %Hok, Herr⟩
  by_cases hbad : credRowBad rows (sint.Z j).toNat row
  · have hlook : names !! row.Name' ≠ none ∨ row.Name' = go!"" := by
      rcases hbad with h | ⟨q, hq, hqn⟩
      · exact Or.inr h
      · refine Or.inl ?_
        have hsome : names !! row.Name' = some q :=
          (Hnames row.Name' q).mpr (Or.inl ⟨q, hq, hqn, rfl⟩)
        simp [hsome]
    iapply (wp_credential_body_error c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev old row
      v0 v1 v2 names V (DFrac.own 1) j _ hlook (herr row hmem)) $$
      [$Hinit $Hfmt Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap]
    · iframe
    iintro %e ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, HVmap⟩
    simp only [sliceStepPost]
    iright
    iright
    iexists #()
    isplitr
    · ipureintro
      rfl
    iintro Hsl
    iapply Herr $$ [] [Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap Hviews] [Hsl]
    · ipureintro
      exact ⟨hrow, hbad⟩
    · iexists row, names, V
      iframe
      isplitl []
      · iexact Hinit
      ipureintro
      exact ⟨Hnames, HV⟩
    iexact Hsl
  · have hbad' : ¬ (row.Name' = go!"" ∨
        ∃ q ∈ rows.take (sint.Z j).toNat, q.Name' = row.Name') := hbad
    have hne' : row.Name' ≠ go!"" := fun h => hbad' (Or.inl h)
    have hfreshname : ∀ q ∈ rows.take (sint.Z j).toNat, q.Name' ≠ row.Name' :=
      fun q hq hqn => hbad' (Or.inr ⟨q, hq, hqn⟩)
    have hgood : ¬ credRowBad rows (sint.Z j).toNat row := hbad
    have hfresh : names !! row.Name' = none := by
      rcases hlook : names !! row.Name' with _ | r
      · rfl
      · exfalso
        rcases (Hnames row.Name' r).mp hlook with ⟨q, hq, hqn, _⟩ | h0
        · exact hfreshname q hq hqn
        · rw [hnew row hmem] at h0
          simp at h0
    by_cases hk : row.Attributes'.Kind' = go!"github-app"
    · iapply (wp_credential_body_app_freshName c_ptr cl row_ptr revision_ptr res0 res1 res2
        cv rev old row v0 v1 v2 names V j _ hk hne' hfresh) $$
        [$Hinit Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap]
      · iframe
      iintro %view ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, HVmap, Hview⟩
      ihave Hviews2 : ownViews (<[credKey row.Name' := view]> V)
          (fun _ => (∅ : GMap GoPolicyID Loc)) $$ [Hview Hviews]
      · simp only [ownViews]
        iapply (Iris.BI.BigSepM.bigSepM_insert (m := V) (i := credKey row.Name') (x := view)
          (Φ := fun (_ : GoResourceKey) (v : Loc) => iprop(v ↦$ (∅ : GMap GoPolicyID Loc)))
          (credView_fresh hfreshname (hviewsnew row hmem) HV)).2
        isplitl [Hview]
        · iexact Hview
        · iexact Hviews
      simp only [sliceStepPost]
      ileft
      isplitr
      · ipureintro
        exact Or.inl trivial
      isplitl [Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap Hviews2]
      · iexists row, (<[row.Name' := row]> names), (<[credKey row.Name' := view]> V)
        iframe
        isplitl []
        · iexact Hinit
        ipureintro
        exact ⟨credNames_step hrow hfreshname (hnew row hmem) Hnames,
          credViews_step_app hrow hk HV⟩
      isplitl []
      · iexact Hfmt
      isplitr
      · ipureintro
        exact credPrefixOk_step hrow Hok hgood
      iexact Herr
    · iapply (wp_credential_body_notApp_freshName c_ptr cl row_ptr revision_ptr res0 res1 res2
        cv rev old row v0 v1 v2 names V (DFrac.own 1) j _ hk hne' hfresh) $$
        [$Hinit Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap]
      · iframe
      iintro ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, HVmap⟩
      simp only [sliceStepPost]
      ileft
      isplitr
      · ipureintro
        exact Or.inl trivial
      isplitl [Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap Hviews]
      · iexists row, (<[row.Name' := row]> names), V
        iframe
        isplitl []
        · iexact Hinit
        ipureintro
        exact ⟨credNames_step hrow hfreshname (hnew row hmem) Hnames,
          credViews_step_notApp hrow hk HV⟩
      isplitl []
      · iexact Hfmt
      isplitr
      · ipureintro
        exact credPrefixOk_step hrow Hok hgood
      iexact Herr

end loop

end Perennial.CipherBridge
