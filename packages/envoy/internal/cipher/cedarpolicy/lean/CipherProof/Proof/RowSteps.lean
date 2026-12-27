/-
The four steps of a loop over rows that fills a map by name and makes a view for some rows, for any row
type. The credential loop uses them at `CredentialRow`, and the two controls at the end prove its own
four lemmas from these alone.
-/
module

public import CipherProof.Proof.CredentialLoop

@[expose] public section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section rows
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable {R : Type}

/--
What a map keyed by a row's name holds after one more row, for any row type and any name
function. The row's name is new: no row already seen has it, and the map the loop started from
does not.

The credential loop's `credNames_step` is this at `CredentialRow.Name'`; the profile loop needs
it at `ProfileRow.Name'`, which is the same argument over a different type.
-/
theorem rowNames_step {rows : List R} {n : Nat} {row : R} {nm : R → GoString}
    {names names₀ : GMap GoString R}
    (hrow : rows[n]? = some row)
    (hfreshname : ∀ q ∈ rows.take n, nm q ≠ nm row)
    (hnew0 : names₀ !! nm row = none)
    (Hnames : ∀ (s : GoString) (r : R), names !! s = some r ↔
      ((∃ q ∈ rows.take n, nm q = s ∧ r = q) ∨ names₀ !! s = some r)) :
    ∀ (s : GoString) (r : R),
      (<[nm row := row]> names) !! s = some r ↔
        ((∃ q ∈ rows.take (n + 1), nm q = s ∧ r = q) ∨ names₀ !! s = some r) := by
  intro s r
  by_cases hs : nm row = s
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

/--
A row's view key is not yet a key of `resourceViews`: the map the loop started from does not
have it, and no row already seen has that name, which the key's injectivity turns into the key.

`hkey` is the injectivity the loop needs and nothing more: two rows with one key have one name.
-/
theorem rowView_fresh {rows : List R} {n : Nat} {row : R} {nm : R → GoString}
    {vk : R → GoResourceKey} {mk : R → Prop} {V V₀ : GMap GoResourceKey Loc}
    (hkey : ∀ q : R, vk q = vk row → nm q = nm row)
    (hfreshname : ∀ q ∈ rows.take n, nm q ≠ nm row)
    (hview0 : V₀ !! (vk row) = none)
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n, mk q ∧ k = vk q)) :
    V !! (vk row) = none := by
  rcases hlook : V !! (vk row) with _ | view
  · rfl
  · exfalso
    have hsome : (V !! (vk row)).isSome := by rw [hlook]; rfl
    rcases (HV (vk row)).mp hsome with h0 | ⟨q, hq, _, hqk⟩
    · rw [hview0] at h0
      exact Bool.noConfusion h0
    · exact hfreshname q hq (hkey q hqk.symm)

/-- What the view map holds after one more row that makes a view. -/
theorem rowViews_step_app {rows : List R} {n : Nat} {row : R}
    {vk : R → GoResourceKey} {mk : R → Prop} {V V₀ : GMap GoResourceKey Loc} {view : Loc}
    (hrow : rows[n]? = some row) (hk : mk row)
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n, mk q ∧ k = vk q)) :
    ∀ k : GoResourceKey, ((<[vk row := view]> V) !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take (n + 1), mk q ∧ k = vk q) := by
  intro k
  by_cases hkk : vk row = k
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

/-- What the view map holds after one more row that makes none: the same. -/
theorem rowViews_step_notApp {rows : List R} {n : Nat} {row : R}
    {vk : R → GoResourceKey} {mk : R → Prop} {V V₀ : GMap GoResourceKey Loc}
    (hrow : rows[n]? = some row) (hk : ¬ mk row)
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n, mk q ∧ k = vk q)) :
    ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take (n + 1), mk q ∧ k = vk q) := by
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

end rows

section controls
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]

/-- Control: the credential loop's four pure lemmas are these four at `CredentialRow`, with the
kind test as the predicate and `credKey` as the key. Each is the committed statement, proved
only from the generic one. -/
theorem credNames_step_ofRow {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {names names₀ : GMap GoString CredentialRow}
    (hrow : rows[n]? = some row)
    (hfreshname : ∀ q ∈ rows.take n, q.Name' ≠ row.Name')
    (hnew0 : names₀ !! row.Name' = none)
    (Hnames : ∀ (s : GoString) (r : CredentialRow), names !! s = some r ↔
      ((∃ q ∈ rows.take n, q.Name' = s ∧ r = q) ∨ names₀ !! s = some r)) :
    ∀ (s : GoString) (r : CredentialRow),
      (<[row.Name' := row]> names) !! s = some r ↔
        ((∃ q ∈ rows.take (n + 1), q.Name' = s ∧ r = q) ∨ names₀ !! s = some r) :=
  rowNames_step (nm := CredentialRow.Name') hrow hfreshname hnew0 Hnames

theorem credView_fresh_ofRow {rows : List CredentialRow} {n : Nat} {row : CredentialRow}
    {V V₀ : GMap GoResourceKey Loc}
    (hfreshname : ∀ q ∈ rows.take n, q.Name' ≠ row.Name')
    (hview0 : V₀ !! (credKey row.Name') = none)
    (HV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      ((V₀ !! k).isSome ∨ ∃ q ∈ rows.take n,
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name')) :
    V !! (credKey row.Name') = none :=
  rowView_fresh (nm := CredentialRow.Name') (vk := fun q => credKey q.Name')
    (mk := fun q => q.Attributes'.Kind' = go!"github-app")
    (fun _ h => credKey_inj h) hfreshname hview0 HV

end controls

end Perennial.CipherBridge
