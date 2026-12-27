/-
`compile` itself, from its first line (`snapshot.go:36`), for a revision whose credentials or profiles it
refuses: it returns nil, nil and an error. It gets there before the loop over the policies, so nothing is
assumed of `ParsePolicy`.
-/
module

public import CipherProof.Proof.LoopEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

/-- A revision whose credentials or profiles `compile` refuses: some credential's name is empty or an earlier
one's, or some profile's is, or a profile names a credential that the revision does not have. -/
def setupRefused [GooseExts] (creds : List CredentialRow) (profs : List ProfileRow) : Prop :=
  (∃ (m : Nat) (r : CredentialRow), creds[m]? = some r ∧
      (r.Name' = go!"" ∨ ∃ q ∈ creds.take m, q.Name' = r.Name')) ∨
    ∃ (m : Nat) (r : ProfileRow), profs[m]? = some r ∧
      (r.Name' = go!"" ∨ (∃ q ∈ profs.take m, q.Name' = r.Name') ∨ ¬ ∃ q ∈ creds, q.Name' = r.Credential')

section refuses
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [rev_sem : github_com.sjawhar.envoy.«internal».cipher.policyrev.Assumptions]

-- With this step on, a loop is unfolded into a plain `for` before a theorem about it can apply.
attribute [-instance] pure_wp_slice_for_range in
theorem wp_compile_refuses_setup (rev : w64) (rows : Rows) (creds : List CredentialRow) (profs : List ProfileRow)
    (dq : DFrac) (hrefused : setupRefused creds profs) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile)) (Val #rev)) (Val #rows))
    {{ (e : GoInterfaceOk), RET (PairV (PairV #(null : Loc) #(map.nil : GoMap)) #(interface.ok e));
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs }} := by
  wp_start as ⟨Hcreds, Hprofs⟩
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  haveI : go.IntoValInj GoResourceKey := intoValInj_resourceKey (hlc := hlc) (GF := GF)
  wp_auto
  wp_apply (wp_map_make2 (K := GoString) (V := CredentialRow) _ _ _) as %mc Hmc
  try wp_auto
  wp_apply (wp_map_make2 (K := GoString) (V := ProfileRow) _ _ _) as %mp Hmp
  try wp_auto
  wp_apply (wp_map_make2 (K := GoPolicyID) (V := Loc) _ _ _) as %mq Hmq
  try wp_auto
  wp_apply (wp_map_make2 (K := GoResourceKey) (V := Loc) _ _ _) as %mv Hmv
  try wp_auto
  wp_apply (wp_map_make1 (K := GoEntityUID) (V := Bool) _ _) as %mi Hmi
  try wp_auto
  let cv : Compiled := ⟨mc, mp, zero_val GoSlice, mq, mv, mi⟩
  -- the loop over the credentials
  wp_bind (App (App (Val (slice.forRange CredentialRow.ty)) _) _)
  iapply (wp_wand (Φ := credLoopEnds c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr» «$res2_ptr» cv rev
    null map.nil interface.nil ∅ ∅ rows.Credentials' dq creds))
    $$ [Hcreds «$res0» «$res1» «$res2» revision Hmc Hmv «$r0» c row]
  · -- a closure that `compile` writes out is the value that the theorems about loops take
    rw [recv_eq_func_mk]
    have hloop := wp_credential_loop_ends (GF := GF) c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr»
      «$res2_ptr» cv rev null map.nil interface.nil ∅ ∅ rows.Credentials' creds dq (fun r _ => by simp)
      (fun r _ => by simp)
    unfold credentialBody credentialBodyExpr credentialBodyExprOf at hloop
    iapply hloop $$ Hpkg2 Hcreds
    unfold credLoopInv
    iexists (zero_val CredentialRow), ∅, ∅
    iframe
    isplitr
    · iexact Hpkg
    isplitr
    · unfold ownViews
      iapply Iris.BI.BigSepM.bigSepM_empty.2
      itrivial
    ipureintro
    exact ⟨fun s r => by simp, fun k => by simp⟩
  iintro %v Hends
  unfold credLoopEnds
  icases Hends with ⟨Hcreds, (⟨⟨%hv, %hok⟩, Hinv⟩ | ⟨%e, %m, %r, ⟨%hv, %hbad⟩, Hinv⟩)⟩
  rotate_left
  · subst hv
    unfold credLoopInv
    icases Hinv with ⟨%old, %names, %V, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», -⟩
    wp_auto
    iapply HΦ
    iframe
  subst hv
  unfold credLoopInv
  icases Hinv with ⟨%old, %names, %V, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», Hmc, Hmv, Hviews, %hnames⟩
  wp_auto
  -- the loop over the profiles
  wp_bind (App (App (Val (slice.forRange ProfileRow.ty)) _) _)
  iapply (wp_wand (Φ := profLoopEnds c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr» «$res2_ptr» cv rev
    null map.nil interface.nil names (DFrac.own 1) ∅ V rows.Profiles' dq profs))
    $$ [Hprofs «$res0» «$res1» «$res2» revision Hmc Hmp Hmv Hviews Hcl c row]
  · rw [recv_eq_func_mk]
    have hloop := wp_profile_loop_ends (GF := GF) c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr»
      «$res2_ptr» cv rev null map.nil interface.nil names (DFrac.own 1) ∅ V rows.Profiles' profs dq
      (fun r _ => by simp) (fun r _ => profile_views_new hnames.2 r)
    unfold profileBody profileBodyExpr profileBodyExprOf at hloop
    iapply hloop $$ Hpkg2 Hprofs
    unfold profLoopInv
    iexists (zero_val ProfileRow), ∅, V
    iframe
    isplitr
    · iexact Hpkg
    ipureintro
    exact ⟨fun s r => by simp, fun k => by simp⟩
  iintro %v2 Hends
  unfold profLoopEnds
  icases Hends with ⟨Hprofs, (⟨⟨%hv2, %hok2⟩, -⟩ | ⟨%e, %m, %r, ⟨%hv2, %hbad2⟩, Hinv⟩)⟩
  rotate_left
  · subst hv2
    unfold profLoopInv
    icases Hinv with ⟨%old2, %pnames, %V2, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», -⟩
    wp_auto
    iapply HΦ
    iframe
  -- both loops ended normally, so the revision is not one that is refused
  exfalso
  rcases hrefused with ⟨m, r, hr, hbad⟩ | ⟨m, r, hr, hbad⟩
  · exact hok m r (List.getElem?_eq_some_iff.mp hr).1 hr hbad
  · refine hok2 m r (List.getElem?_eq_some_iff.mp hr).1 hr ?_
    rcases hbad with h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · refine Or.inr (Or.inr ?_)
      rcases hc : names !! r.Credential' with _ | cr
      · rfl
      · rcases (hnames.1 r.Credential' cr).mp hc with ⟨q, hq, hqn, -⟩ | h0
        · exact absurd ⟨q, List.mem_of_mem_take hq, hqn⟩ h
        · simp at h0

end refuses

/-- A control: the condition is one that a revision can fail to meet. One credential and one profile that uses
it are not refused, so the theorem does not say that `compile` always returns an error. -/
theorem setupRefused_control [GooseExts] (c : CredentialRow) (p : ProfileRow) (hc : c.Name' = go!"a")
    (hp : p.Name' = go!"b") (hpc : p.Credential' = go!"a") : ¬ setupRefused [c] [p] := by
  rintro (⟨m, r, hr, hbad⟩ | ⟨m, r, hr, hbad⟩)
  · rcases m with _ | m
    · simp only [List.getElem?_cons_zero, Option.some.injEq] at hr
      subst hr
      rcases hbad with h | ⟨q, hq, -⟩
      · rw [hc] at h; exact absurd h (by decide)
      · simp at hq
    · simp at hr
  · rcases m with _ | m
    · simp only [List.getElem?_cons_zero, Option.some.injEq] at hr
      subst hr
      rcases hbad with h | ⟨q, hq, -⟩ | h
      · rw [hp] at h; exact absurd h (by decide)
      · simp at hq
      · exact h ⟨c, by simp, by rw [hc, hpc]⟩
    · simp at hr

end Perennial.CipherBridge
