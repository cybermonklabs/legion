/-
The two loops that fill the credentials and the profiles, in the form that `compile` itself needs: each ends in
one of two ways, and says which. `wp_credential_loop` and `wp_profile_loop` carry the caller's continuation in
their invariant, and a caller has one continuation for both ways out.
-/
module

public import CipherProof.Proof.SetupLoops

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section post
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- How the credential loop ends: past its last row, with every name non-empty and new, or in a return with an
error in the result cells, at a row whose name is empty or repeats an earlier one. -/
def credLoopEnds (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (names₀ : GMap GoString CredentialRow)
    (V₀ : GMap GoResourceKey Loc) (sl : GoSlice) (dq : DFrac) (rows : List CredentialRow) (v : val) : IProp GF :=
  iprop((sl ↦*{dq} rows) ∗
    ((⌜v = executeVal ∧ credPrefixOk rows rows.length⌝ ∗
        credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ rows rows.length) ∨
      (∃ (e : GoInterfaceOk) (m : Nat) (r : CredentialRow),
        ⌜v = returnVal #() ∧ rows[m]? = some r ∧ credRowBad rows m r⌝ ∗
        credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev null map.nil (interface.ok e) names₀ V₀
          rows m)))

theorem wp_credential_loop_ends
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (names₀ : GMap GoString CredentialRow)
    (V₀ : GMap GoResourceKey Loc) (sl : GoSlice) (rows : List CredentialRow) (dq : DFrac)
    (hnew : ∀ r ∈ rows, names₀ !! r.Name' = none) (hviewsnew : ∀ r ∈ rows, V₀ !! (credKey r.Name') = none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.fmt) -∗ (sl ↦*{dq} rows : IProp GF) -∗
      credLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ rows 0 -∗
      WP (App (App (Val (slice.forRange CredentialRow.ty)) (Val #sl))
        (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2)))
        {{ credLoopEnds c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ sl dq rows }} := by
  iintro #Hfmt Hsl Hinv
  iapply (wp_credential_loop c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ sl rows dq
    (credLoopEnds c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ sl dq rows)
    hnew hviewsnew) $$ Hsl [Hinv]
  · unfold credLoopInvAny
    iframe Hinv
    isplitr
    · iexact Hfmt
    isplitr
    · ipureintro
      intro m r hm
      exact absurd hm (Nat.not_lt_zero m)
    iintro %e %m %r %hbad Hinv Hsl
    unfold credLoopEnds
    iframe Hsl
    iright
    iexists e, m, r
    iframe Hinv
    ipureintro
    exact ⟨rfl, hbad⟩
  iintro Hany Hsl
  unfold credLoopInvAny credLoopEnds
  icases Hany with ⟨Hinv, -, %hok, -⟩
  iframe Hsl
  ileft
  iframe Hinv
  ipureintro
  exact ⟨rfl, hok⟩

/-- How the profile loop ends: past its last row, with every name non-empty and new and every credential
there, or in a return with an error, at a row that fails one of those tests. -/
def profLoopEnds (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc) (sl : GoSlice) (dq : DFrac)
    (rows : List ProfileRow) (v : val) : IProp GF :=
  iprop((sl ↦*{dq} rows) ∗
    ((⌜v = executeVal ∧ profPrefixOk creds rows rows.length⌝ ∗
        profLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ rows
          rows.length) ∨
      (∃ (e : GoInterfaceOk) (m : Nat) (r : ProfileRow),
        ⌜v = returnVal #() ∧ rows[m]? = some r ∧ profRowBad creds rows m r⌝ ∗
        profLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev null map.nil (interface.ok e) creds dqc
          profs₀ V₀ rows m)))

theorem wp_profile_loop_ends
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs₀ : GMap GoString ProfileRow) (V₀ : GMap GoResourceKey Loc) (sl : GoSlice) (rows : List ProfileRow)
    (dq : DFrac) (hnew : ∀ r ∈ rows, profs₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (profKey (profAction r) r.Name') = none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.fmt) -∗ (sl ↦*{dq} rows : IProp GF) -∗
      profLoopInv c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ rows 0 -∗
      WP (App (App (Val (slice.forRange ProfileRow.ty)) (Val #sl))
        (Val #(profileBody c_ptr row_ptr revision_ptr res0 res1 res2)))
        {{ profLoopEnds c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ sl dq
            rows }} := by
  iintro #Hfmt Hsl Hinv
  iapply (wp_profile_loop c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ sl rows
    dq (profLoopEnds c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 creds dqc profs₀ V₀ sl dq rows)
    hnew hviewsnew) $$ Hsl [Hinv]
  · unfold profLoopInvAny
    iframe Hinv
    isplitr
    · iexact Hfmt
    isplitr
    · ipureintro
      intro m r hm
      exact absurd hm (Nat.not_lt_zero m)
    iintro %e %m %r %hbad Hinv Hsl
    unfold profLoopEnds
    iframe Hsl
    iright
    iexists e, m, r
    iframe Hinv
    ipureintro
    exact ⟨rfl, hbad⟩
  iintro Hany Hsl
  unfold profLoopInvAny profLoopEnds
  icases Hany with ⟨Hinv, -, %hok, -⟩
  iframe Hsl
  ileft
  iframe Hinv
  ipureintro
  exact ⟨rfl, hok⟩

end post

end Perennial.CipherBridge
