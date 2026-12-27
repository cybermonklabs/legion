/-
The loop of `compile` over a revision's credentials, for rows whose names are not empty and are distinct.
On other rows `compile` returns an error, and that is not proved here.
-/
module

public import CipherProof.Proof.CredentialStep
public import CipherProof.Proof.SliceRange
public import CipherProof.Proof.Keys

@[expose] public section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.internal.cipher.cedarpolicy
open github_com.sjawhar.envoy.internal.cipher.policyrev

section pure
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]

/-- What `credentials` holds after one more row. The row's name is new: no row already seen has
it, and the map the loop started from does not. -/
theorem credNames_step {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {names names₀ : GMap GoString CredentialRow}
    (hrow : rows[n]? = some row)
    (hfreshname : ∀ q ∈ rows.take n, q.Name' ≠ row.Name')
    (hnew0 : names₀ !! row.Name' = none)
    (Hnames : ∀ (s : GoString) (r : CredentialRow), names !! s = some r ↔
      ((∃ q ∈ rows.take n, q.Name' = s ∧ r = q) ∨ names₀ !! s = some r)) :
    ∀ (s : GoString) (r : CredentialRow),
      (<[row.Name' := row]> names) !! s = some r ↔
        ((∃ q ∈ rows.take (n + 1), q.Name' = s ∧ r = q) ∨ names₀ !! s = some r) := by
  intro s r
  by_cases hs : row.Name' = s
  · subst hs
    constructor
    · intro h
      have hr : r = row := by
        simpa [GMap.lookup_insert_eq_iff] using h.symm
      subst hr
      exact Or.inl ⟨r, (mem_take_succ hrow r).mpr (Or.inr rfl), rfl, rfl⟩
    · intro h
      have hr : r = row := by
        rcases h with ⟨q, hq, hqn, hrq⟩ | h0
        · rcases (mem_take_succ hrow q).mp hq with hq' | hqrow
          · exact absurd hqn (hfreshname q hq')
          · subst hqrow
            exact hrq
        · rw [hnew0] at h0
          simp at h0
      subst hr
      simp [GMap.lookup_insert_eq_iff]
  · rw [GMap.lookup_insert_eq_iff, if_neg hs, Hnames s r]
    constructor
    · intro h
      rcases h with ⟨q, hq, hqn, hrq⟩ | h0
      · exact Or.inl ⟨q, (mem_take_succ hrow q).mpr (Or.inl hq), hqn, hrq⟩
      · exact Or.inr h0
    · intro h
      rcases h with ⟨q, hq, hqn, hrq⟩ | h0
      · rcases (mem_take_succ hrow q).mp hq with hq' | hqrow
        · exact Or.inl ⟨q, hq', hqn, hrq⟩
        · subst hqrow
          exact absurd hqn hs
      · exact Or.inr h0

/-- The key of a row whose kind is `github-app` is not yet a key of `resourceViews`: the map the
loop started from does not have it, and no row already seen has that name, which `credKey_inj`
turns into the key. -/
theorem credView_fresh {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {V V₀ : GMap GoResourceKey Loc}
    (hfreshname : ∀ q ∈ rows.take n, q.Name' ≠ row.Name')
    (hview0 : V₀ !! (credKey row.Name') = none)
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name')) :
    V !! (credKey row.Name') = none := by
  rcases hlook : V !! (credKey row.Name') with _ | view
  · rfl
  · exfalso
    have hsome : (V !! (credKey row.Name')).isSome := by rw [hlook]; rfl
    rcases (HV (credKey row.Name')).mp hsome with h0 | ⟨q, hq, _, hqk⟩
    · rw [hview0] at h0
      exact Bool.noConfusion h0
    · exact hfreshname q hq (credKey_inj hqk.symm)

/-- What `resourceViews` holds after one more row whose kind is `github-app`. -/
theorem credViews_step_app {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {V V₀ : GMap GoResourceKey Loc} {view : Loc}
    (hrow : rows[n]? = some row) (hk : row.Attributes'.Kind' = go!"github-app")
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name')) :
    ∀ k : GoResourceKey, ((<[credKey row.Name' := view]> V) !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take (n + 1),
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name') := by
  intro k
  by_cases hkk : credKey row.Name' = k
  · subst hkk
    simp only [GMap.lookup_insert_eq_iff, if_pos rfl, Option.isSome_some]
    exact iff_of_true rfl (Or.inr ⟨row, (mem_take_succ hrow row).mpr (Or.inr rfl), hk, rfl⟩)
  · simp only [GMap.lookup_insert_eq_iff, if_neg hkk]
    rw [HV k]
    constructor
    · intro h
      rcases h with h0 | ⟨q, hq, hqk, hqn⟩
      · exact Or.inl h0
      · exact Or.inr ⟨q, (mem_take_succ hrow q).mpr (Or.inl hq), hqk, hqn⟩
    · intro h
      rcases h with h0 | ⟨q, hq, hqk, hqn⟩
      · exact Or.inl h0
      · rcases (mem_take_succ hrow q).mp hq with hq' | rfl
        · exact Or.inr ⟨q, hq', hqk, hqn⟩
        · exact absurd hqn.symm hkk

/-- What `resourceViews` holds after one more row whose kind is not `github-app`: the same. -/
theorem credViews_step_notApp {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {V V₀ : GMap GoResourceKey Loc}
    (hrow : rows[n]? = some row) (hk : row.Attributes'.Kind' ≠ go!"github-app")
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name')) :
    ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take (n + 1),
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name') := by
  intro k
  rw [HV k]
  constructor
  · intro h
    rcases h with h0 | ⟨q, hq, hqk, hqn⟩
    · exact Or.inl h0
    · exact Or.inr ⟨q, (mem_take_succ hrow q).mpr (Or.inl hq), hqk, hqn⟩
  · intro h
    rcases h with h0 | ⟨q, hq, hqk, hqn⟩
    · exact Or.inl h0
    · rcases (mem_take_succ hrow q).mp hq with hq' | rfl
      · exact Or.inr ⟨q, hq', hqk, hqn⟩
      · exact absurd hqk hk

end pure

section loop
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/--
What the credential loop holds after the first `n` rows: the two maps, one empty view per key of
`resourceViews`, and two facts about what is in them.

The maps it starts from are not assumed empty. `resourceViews` is the map the profile loop adds
to, so the facts are stated against the maps the loop begins with, `names₀` and `V₀`.
-/
noncomputable def credLoopInv (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (names₀ : GMap GoString CredentialRow) (V₀ : GMap GoResourceKey Loc)
    (rows : List CredentialRow) (n : Nat) : IProp GF :=
  iprop(∃ (old : CredentialRow) (names : GMap GoString CredentialRow)
      (V : GMap GoResourceKey Loc),
    isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy ∗
    c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗
    res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
    ownMap cv.credentials' (DFrac.own 1) names ∗
    ownMap cv.resourceViews' (DFrac.own 1) V ∗
    ownViews V (fun _ => (∅ : GMap GoPolicyID Loc)) ∗
    ⌜(∀ (s : GoString) (r : CredentialRow), names !! s = some r ↔
        ((∃ q ∈ rows.take n, q.Name' = s ∧ r = q) ∨ names₀ !! s = some r)) ∧
      (∀ k : GoResourceKey, (V !! k).isSome ↔
        ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
          q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name'))⌝)

/--
The credential loop of `compile` (`snapshot.go:44-52`) over rows whose names are not empty and
are distinct, and whose names and keys the starting maps do not already hold.

**Those four are conditions on the input, not facts about the Go.** What the Go does with the
rows they leave out is open and this theorem says nothing about it: an empty name returns
`fmt.Errorf("revision %d: invalid or duplicate credential name %q", …)` at `snapshot.go:46`, and
a repeated name is found in `credentials` by the lookup at `:45` and returns the same error.
Both need a spec for `fmt.Errorf` with `%d` and `%q`, which nothing proves yet.
-/
theorem wp_credential_loop_distinctNonEmptyNames
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (names₀ : GMap GoString CredentialRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (rows : List CredentialRow) (dq : DFrac) (Φ : val → IProp GF)
    (hne : ∀ r ∈ rows, r.Name' ≠ go!"")
    (hdistinct : (rows.map CredentialRow.Name').Nodup)
    (hnew : ∀ r ∈ rows, names₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (credKey r.Name') = none) :
    ⊢ (sl ↦*{dq} rows : IProp GF) -∗
      credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ rows 0 -∗
      (credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ rows
          rows.length -∗ (sl ↦*{dq} rows : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange CredentialRow.ty)) (Val #sl))
        (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2))) {{ Φ }} := by
  iintro Hsl HP HΦ
  iapply (wp_slice_for_range sl rows dq
    (credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ rows)
    #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2) Φ (isPanic_intoVal _) ?_)
      $$ Hsl HP HΦ
  intro j row hj hrow
  have hmem : row ∈ rows := List.mem_of_getElem? hrow
  have hnames_idx : (rows.map CredentialRow.Name')[(sint.Z j).toNat]? = some row.Name' := by
    rw [List.getElem?_map, hrow]
    rfl
  have hfreshname : ∀ q ∈ rows.take (sint.Z j).toNat, q.Name' ≠ row.Name' := by
    intro q hq hqn
    refine not_mem_take_of_getElem? hdistinct hnames_idx ?_
    rw [← List.map_take]
    exact hqn ▸ List.mem_map_of_mem hq
  iintro Hinv
  simp only [credLoopInv]
  icases Hinv with ⟨%old, %names, %V, #Hinit, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred,
    HVmap, Hviews, ⟨%Hnames, %HV⟩⟩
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
      cv rev old row v0 v1 v2 names V j _ hk (hne row hmem) hfresh) $$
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
    iexists row, (<[row.Name' := row]> names), (<[credKey row.Name' := view]> V)
    iframe
    isplitl []
    · iexact Hinit
    ipureintro
    exact ⟨credNames_step hrow hfreshname (hnew row hmem) Hnames,
      credViews_step_app hrow hk HV⟩
  · iapply (wp_credential_body_notApp_freshName c_ptr cl row_ptr revision_ptr res0 res1 res2
      cv rev old row v0 v1 v2 names V (DFrac.own 1) j _ hk (hne row hmem) hfresh) $$
      [$Hinit Hc Hcl Hrow Hrev H0 H1 H2 Hcred HVmap]
    · iframe
    iintro ⟨Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hcred, HVmap⟩
    simp only [sliceStepPost]
    ileft
    isplitr
    · ipureintro
      exact Or.inl trivial
    iexists row, (<[row.Name' := row]> names), V
    iframe
    isplitl []
    · iexact Hinit
    ipureintro
    exact ⟨credNames_step hrow hfreshname (hnew row hmem) Hnames,
      credViews_step_notApp hrow hk HV⟩


end loop

end Perennial.CipherBridge
