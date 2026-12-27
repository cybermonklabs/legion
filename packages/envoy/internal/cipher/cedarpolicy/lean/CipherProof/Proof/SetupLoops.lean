/-
The two loops that fill a new `Compiled` with a revision's credentials and profiles (`snapshot.go:45-69`),
about Go's own `fmt.Errorf`, and the fact that lets the second follow the first.
-/
module

public import CipherProof.Proof.ErrorfRows
public import CipherProof.Proof.ProfileLoop

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section setup
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The profile loop of `compile` for every list of rows, about Go's own `fmt.Errorf`. -/
theorem wp_profile_loop
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (rows : List ProfileRow) (dq : DFrac) (Φ : val → IProp GF)
    (hnew : ∀ r ∈ rows, profs₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (profKey (profAction r) r.Name') = none) :
    ⊢ (sl ↦*{dq} rows : IProp GF) -∗
      profLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
        profs₀ V₀ sl dq Φ rows 0 -∗
      (profLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc
          profs₀ V₀ sl dq Φ rows rows.length -∗ (sl ↦*{dq} rows : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange ProfileRow.ty)) (Val #sl))
        (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2))) {{ Φ }} :=
  wp_profile_loop_any c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ sl rows
    dq Φ hnew hviewsnew (fun r _ => errorf_profile_name rev r.Name')
    (fun r _ => errorf_profile_credential rev r.Name' r.Credential')

end setup

/-- The views that the credential loop leaves, when it started with none, hold no profile's key. This is
the profile loop's premise about the views it starts from. -/
theorem profile_views_new [GooseExts] [GoGlobalContext] {rows : List CredentialRow} {V : GMap GoResourceKey Loc} {n : Nat}
    (hV : ∀ k : GoResourceKey, (V !! k).isSome ↔
      (((∅ : GMap GoResourceKey Loc) !! k).isSome ∨ ∃ q ∈ rows.take n,
        q.Attributes'.Kind' = go!"github-app" ∧ k = credKey q.Name'))
    (r : ProfileRow) : V !! (profKey (profAction r) r.Name') = none := by
  rcases h : V !! (profKey (profAction r) r.Name') with _ | view
  · rfl
  · exfalso
    rcases (hV (profKey (profAction r) r.Name')).mp (by simp [h]) with h0 | ⟨q, -, -, hk⟩
    · simp at h0
    · exact credKey_ne_profKey q.Name' _ _ hk.symm

end Perennial.CipherBridge
