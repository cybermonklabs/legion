/-
The loop of `compile` over a revision's profiles, for every list of rows: it keeps them all, or it returns
an error at the first row whose name is empty or repeats an earlier one, or whose credential is missing.
`herrName` and `herrCred` are premises about `fmt.Errorf`, and `Proof/SetupLoops.lean` has the theorem
without them.
-/
module

public import CipherProof.Proof.ProfileStep
public import CipherProof.Proof.RowSteps

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section loop
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- A profile row makes a view: the credential it names is a GitHub App
(`snapshot.go:62`). The credentials map is the loop's parameter, which it never writes. -/
def profMakesView (creds : GMap GoString CredentialRow) (row : ProfileRow) : Prop :=
  ∃ cr : CredentialRow, creds !! row.Credential' = some cr ∧
    cr.Attributes'.Kind' = go!"github-app"

/-- The row the profile loop refuses: an empty name, a name a row already seen has
(`snapshot.go:55`), or a credential the revision does not hold (`:58`). -/
def profRowBad (creds : GMap GoString CredentialRow) (rows : List ProfileRow) (n : Nat)
    (row : ProfileRow) : Prop :=
  row.Name' = go!"" ∨ (∃ q ∈ rows.take n, q.Name' = row.Name') ∨
    creds !! row.Credential' = none

/-- No row among the first `n` was refused. -/
def profPrefixOk (creds : GMap GoString CredentialRow) (rows : List ProfileRow) (n : Nat) :
    Prop :=
  ∀ (m : Nat) (r : ProfileRow), m < n → rows[m]? = some r → ¬ profRowBad creds rows m r

theorem profPrefixOk_step {creds : GMap GoString CredentialRow} {rows : List ProfileRow}
    {n : Nat} {row : ProfileRow}
    (hrow : rows[n]? = some row) (hok : profPrefixOk creds rows n)
    (hgood : ¬ profRowBad creds rows n row) : profPrefixOk creds rows (n + 1) := by
  intro m r hm hmr
  by_cases h : m < n
  · exact hok m r h hmr
  · have hmn : m = n := by omega
    subst hmn
    have hr : r = row := by simpa using hmr.symm.trans hrow
    subst hr
    exact hgood

/--
What the profile loop holds after `n` rows when no row was refused: the two maps it writes, the
credentials map it only reads, one empty view per key of `resourceViews`, and what is in them.

The maps it starts from are not assumed empty: `resourceViews` is the map the credential loop
left, so the facts are stated against `profs₀` and `V₀`.
-/
def profLoopInv (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc)
    (rows : List ProfileRow) (n : Nat) : IProp GF :=
  iprop(∃ (old : ProfileRow) (profs : GMap GoString ProfileRow)
      (V : GMap GoResourceKey Loc),
    isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
    c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
    res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
    ownMap cv.profiles' (DFrac.own 1) profs ∗
    ownMap cv.credentials' dqc creds ∗
    ownMap cv.resourceViews' (DFrac.own 1) V ∗
    ownViews V (fun _ => (∅ : GMap GoPolicyID Loc)) ∗
    ⌜(∀ (s : GoString) (r : ProfileRow), profs !! s = some r ↔
        ((∃ q ∈ rows.take n, q.Name' = s ∧ r = q) ∨ profs₀ !! s = some r)) ∧
      (∀ k : GoResourceKey, (V !! k).isSome ↔
        ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
          profMakesView creds q ∧ k = profKey (profAction q) q.Name'))⌝)

/--
The invariant the loop carries: `profLoopInv`, `fmt`'s package fact, the record that the prefix
was good, and the continuation for a refused row, which travels inside because
`wp_slice_for_range`'s step is a Lean entailment out of `P n`.
-/
def profLoopInvAny (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled)
    (rev : w64) (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (dq : DFrac) (Φ : val → IProp GF)
    (rows : List ProfileRow) (n : Nat) : IProp GF :=
  iprop(profLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
      profs₀ V₀ rows n ∗
    isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
    ⌜profPrefixOk creds rows n⌝ ∗
    (∀ (e : GoInterfaceOk) (m : Nat) (r : ProfileRow),
      ⌜rows[m]? = some r ∧ profRowBad creds rows m r⌝ -∗
      profLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev null map.nil
        (interface.ok e) creds dqc profs₀ V₀ rows m -∗
      (sl ↦*{dq} rows : IProp GF) -∗ Φ (returnVal #())))

/--
The profile loop of `compile` (`snapshot.go:54-69`) over **any** list of rows.

Either every row is kept, and the loop falls out of its last iteration with `profPrefixOk` — no
name empty, no name a row before it has, and every credential present — or the first row that
fails one of those three tests takes an early return, at `:56` for a name and at `:59` for a
missing credential, and the loop ends in `Φ (returnVal #())` through the continuation the
invariant carries.

The credentials map is read and never written: it is a parameter here, at any fraction, and the
invariant gives it back as it was.
-/
theorem wp_profile_loop_any
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (rows : List ProfileRow) (dq : DFrac) (Φ : val → IProp GF)
    (hnew : ∀ r ∈ rows, profs₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (profKey (profAction r) r.Name') = none)
    (herrName : ∀ r ∈ rows, ErrorfIsError (GF := GF)
      go!"revision %d: invalid or duplicate profile name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #r.Name'])
    (herrCred : ∀ r ∈ rows, ErrorfIsError (GF := GF)
      go!"revision %d: profile %q has no credential %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #r.Name',
        interface.mkOk go.string #r.Credential']) :
    ⊢ (sl ↦*{dq} rows : IProp GF) -∗
      profLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
        profs₀ V₀ sl dq Φ rows 0 -∗
      (profLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
          profs₀ V₀ sl dq Φ rows rows.length -∗ (sl ↦*{dq} rows : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange ProfileRow.ty)) (Val #sl))
        (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))) {{ Φ }} := by
  iintro Hsl HP HΦ
  iapply (wp_slice_for_range sl rows dq
    (profLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
      profs₀ V₀ sl dq Φ rows)
    #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2) Φ (isPanic_intoVal _) ?_)
      $$ Hsl HP HΦ
  intro j row hj hrow
  have hmem : row ∈ rows := List.mem_of_getElem? hrow
  iintro Hinv
  simp only [profLoopInvAny, profLoopInv]
  icases Hinv with ⟨⟨%old, %profs, %V, #Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred,
    HVmap, Hviews, ⟨%Hnames, %HV⟩⟩, #Hfmt, %Hok, Herr⟩
  by_cases hnamebad : row.Name' = go!"" ∨ ∃ q ∈ rows.take (sint.Z j).toNat, q.Name' = row.Name'
  · have hbad : profRowBad creds rows (sint.Z j).toNat row := by
      rcases hnamebad with h | h
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
    have hlook : profs !! row.Name' ≠ none ∨ row.Name' = go!"" := by
      rcases hnamebad with h | ⟨q, hq, hqn⟩
      · exact Or.inr h
      · refine Or.inl ?_
        have hsome : profs !! row.Name' = some q :=
          (Hnames row.Name' q).mpr (Or.inl ⟨q, hq, hqn, rfl⟩)
        simp [hsome]
    iapply (wp_profile_body_error_name c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev
      old row v0 v1 v2 profs creds V (DFrac.own 1) dqc (DFrac.own 1) j _ hlook
      (herrName row hmem)) $$
      [$Hinit $Hfmt Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap]
    · iframe
    iintro %e ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, HVmap⟩
    simp only [sliceStepPost]
    iright
    iright
    iexists #()
    isplitr
    · ipureintro
      rfl
    iintro Hsl
    iapply Herr $$ [] [Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap Hviews] [Hsl]
    · ipureintro
      exact ⟨hrow, hbad⟩
    · iexists row, profs, V
      iframe
      isplitl []
      · iexact Hinit
      ipureintro
      exact ⟨Hnames, HV⟩
    iexact Hsl
  · have hname : row.Name' ≠ go!"" := fun h => hnamebad (Or.inl h)
    have hfreshname : ∀ q ∈ rows.take (sint.Z j).toNat, q.Name' ≠ row.Name' :=
      fun q hq hqn => hnamebad (Or.inr ⟨q, hq, hqn⟩)
    have hfresh : profs !! row.Name' = none := by
      rcases hlook : profs !! row.Name' with _ | r
      · rfl
      · exfalso
        rcases (Hnames row.Name' r).mp hlook with ⟨q, hq, hqn, _⟩ | h0
        · exact hfreshname q hq hqn
        · rw [hnew row hmem] at h0
          simp at h0
    rcases hcreds : creds !! row.Credential' with _ | crow
    · have hbad : profRowBad creds rows (sint.Z j).toNat row := Or.inr (Or.inr hcreds)
      iapply (wp_profile_body_error_noCredential c_ptr cl row_ptr revision_ptr res0 res1 res2
        cv rev old row v0 v1 v2 profs creds V (DFrac.own 1) dqc (DFrac.own 1) j _ hname hfresh
        hcreds (herrCred row hmem)) $$
        [$Hinit $Hfmt Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap]
      · iframe
      iintro %e ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, HVmap⟩
      simp only [sliceStepPost]
      iright
      iright
      iexists #()
      isplitr
      · ipureintro
        rfl
      iintro Hsl
      iapply Herr $$ [] [Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap Hviews] [Hsl]
      · ipureintro
        exact ⟨hrow, hbad⟩
      · iexists row, profs, V
        iframe
        isplitl []
        · iexact Hinit
        ipureintro
        exact ⟨Hnames, HV⟩
      iexact Hsl
    · have hgood : ¬ profRowBad creds rows (sint.Z j).toNat row := by
        rintro (h | h | h)
        · exact hname h
        · exact hnamebad (Or.inr h)
        · rw [hcreds] at h
          exact absurd h (by simp)
      have hkeyinj : ∀ q : ProfileRow,
          profKey (profAction q) q.Name' = profKey (profAction row) row.Name' →
          q.Name' = row.Name' := fun _ h => profKey_inj h
      by_cases hkind : crow.Attributes'.Kind' = go!"github-app"
      · have hmake : profMakesView creds row := ⟨crow, hcreds, hkind⟩
        iapply (wp_profile_body_app c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev old row
          crow v0 v1 v2 profs creds V dqc j _ hname hfresh hcreds hkind) $$
          [$Hinit Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap]
        · iframe
        iintro %view ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, HVmap, Hview⟩
        ihave Hviews2 : ownViews (<[profKey (profAction row) row.Name' := view]> V)
            (fun _ => (∅ : GMap GoPolicyID Loc)) $$ [Hview Hviews]
        · simp only [ownViews]
          iapply (Iris.BI.BigSepM.bigSepM_insert (m := V)
            (i := profKey (profAction row) row.Name') (x := view)
            (Φ := fun (_ : GoResourceKey) (v : Loc) => iprop(v ↦$ (∅ : GMap GoPolicyID Loc)))
            (rowView_fresh (nm := ProfileRow.Name')
              (vk := fun q => profKey (profAction q) q.Name')
              (mk := profMakesView creds) hkeyinj hfreshname (hviewsnew row hmem) HV)).2
          isplitl [Hview]
          · iexact Hview
          · iexact Hviews
        simp only [sliceStepPost]
        ileft
        isplitr
        · ipureintro
          exact Or.inl trivial
        isplitl [Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap Hviews2]
        · iexists row, (<[row.Name' := row]> profs),
            (<[profKey (profAction row) row.Name' := view]> V)
          iframe
          isplitl []
          · iexact Hinit
          ipureintro
          exact ⟨rowNames_step (nm := ProfileRow.Name') hrow hfreshname (hnew row hmem) Hnames,
            rowViews_step_app (vk := fun q => profKey (profAction q) q.Name')
              (mk := profMakesView creds) hrow hmake HV⟩
        isplitl []
        · iexact Hfmt
        isplitr
        · ipureintro
          exact profPrefixOk_step hrow Hok hgood
        iexact Herr
      · have hnotmake : ¬ profMakesView creds row := by
          rintro ⟨cr, hcr, hk⟩
          rw [hcreds] at hcr
          have hcc : cr = crow := by simpa using hcr.symm
          subst hcc
          exact hkind hk
        iapply (wp_profile_body_notApp c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev old
          row crow v0 v1 v2 profs creds V dqc (DFrac.own 1) j _ hname hfresh hcreds hkind) $$
          [$Hinit Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap]
        · iframe
        iintro ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hprof, Hcred, HVmap⟩
        simp only [sliceStepPost]
        ileft
        isplitr
        · ipureintro
          exact Or.inl trivial
        isplitl [Hc Hcl Hrow Hrev H0 H1 H2 Hprof Hcred HVmap Hviews]
        · iexists row, (<[row.Name' := row]> profs), V
          iframe
          isplitl []
          · iexact Hinit
          ipureintro
          exact ⟨rowNames_step (nm := ProfileRow.Name') hrow hfreshname (hnew row hmem) Hnames,
            rowViews_step_notApp (vk := fun q => profKey (profAction q) q.Name')
              (mk := profMakesView creds) hrow hnotmake HV⟩
        isplitl []
        · iexact Hfmt
        isplitr
        · ipureintro
          exact profPrefixOk_step hrow Hok hgood
        iexact Herr

end loop

end Perennial.CipherBridge
