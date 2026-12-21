import Legion.Proof.Daemon.HighestRel

/-!
`func (st *stepping) above(id ID) bool` of legion's `internal/core/daemon/table.go:290` (origin/main
e8e1d26), as Goose translates it, returns `Daemon.above` of `Cores.Daemon.Table`: a range loop over
a slice of structs, with string and `int64` comparisons and a `return` from inside the loop.
-/

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.internal.core.daemon

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.Assumptions]

/-- For every Cores list of `Highest` rows `hs` and Cores `ID` `idm`, the Go call `st.above(id)`,
where the field `st.t.Highest` holds a slice `sl` whose elements hold `hs` and `id` holds `idm`,
returns, without panicking, `Daemon.above hs idm`, and gives back both points-tos. The proof needs
only that one field of `*st`, which `above` reads. -/
theorem wp_stepping_above (st : Loc) (sl : GoSlice) (dq : DFrac)
    (hs : List _root_.Daemon.Highest) (idm : _root_.Daemon.ID) (idg : ID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon ∗
        ⌜idg = idToGo idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦{dq} sl ∗ sl ↦*{dq} (hs.map highestToGo) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"above")) (Val #idg))
    {{ (b : Bool), RET #b; ⌜b = _root_.Daemon.above hs idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦{dq} sl ∗ sl ↦*{dq} (hs.map highestToGo) }} := by
  wp_start as ⟨%hid, Hst, Hs⟩
  subst hid
  wp_auto
  ihave %Hlen := ownSlice_len $$ Hs
  simp only [List.length_map] at Hlen
  ihave IH : iprop(∃ (n : w64) (hv : Highest),
      "i" ∷ i_ptr ↦ n ∗
      "h" ∷ h_ptr ↦ hv ∗
      "%Hn" ∷ ⌜0 ≤ sint.Z n ∧ sint.Z n ≤ sint.Z sl.len⌝ ∗
      "%Hpre" ∷ ⌜_root_.Daemon.highestOf idm.kind idm.subject (hs.take (sint.Z n).toNat) = none⌝)
    $$ [i h]
  · iexists _, _
    iframe
    ipureintro
    refine ⟨⟨by word, by word⟩, ?_⟩
    simp [_root_.Daemon.highestOf]
  wp_for IH
  wp_if_destruct
  · have Hlt : (sint.Z n).toNat < hs.length := by word
    obtain ⟨hm, Hhm⟩ : ∃ hm, hs[(sint.Z n).toNat]? = some hm :=
      ⟨_, List.getElem?_eq_getElem Hlt⟩
    have Hx : (hs.map highestToGo)[(sint.Z n).toNat]? = some (highestToGo hm) := by
      simp [Hhm]
    simp only [show 0 ≤ sint.Z n ∧ sint.Z n < sint.Z sl.len from ⟨Hn.1, Hif⟩,
      _root_.and_self, ↓reduceIte]
    wp_apply wp_load_slice_index sl (sint.Z n) (hs.map highestToGo) dq
      (highestToGo hm) Hn.1 $$ [Hs] with Hs
    · iframe; ipureintro; exact Hx
    try wp_auto
    wp_if_destruct
    · have hk : hm.kind = idm.kind := stringToGoString_inj Hif
      try wp_auto
      wp_if_destruct
      · have hsub : hm.subject = idm.subject := stringToGoString_inj Hif
        have hres := highestOf_of_take_match Hpre Hhm ⟨hk, hsub⟩
        try wp_auto
        wp_for_post
        iapply HΦ
        iframe
        ipureintro
        simp [_root_.Daemon.above, hres, Int64.lt_iff_toInt_lt]
      · have hsub : hm.subject ≠ idm.subject := fun h => Hif (congrArg stringToGoString h)
        have hnext := highestOf_take_succ_none Hpre Hhm (fun h => hsub h.2)
        try wp_auto
        wp_for_post
        iframe
        iexists _, _
        iframe
        ipureintro
        refine ⟨⟨by word, by word⟩, ?_⟩
        rw [show (sint.Z (n + W64 1)).toNat = (sint.Z n).toNat + 1 by word]
        exact hnext
    · have hk : hm.kind ≠ idm.kind := fun h => Hif (congrArg stringToGoString h)
      have hnext := highestOf_take_succ_none Hpre Hhm (fun h => hk h.1)
      try wp_auto
      wp_for_post
      iframe
      iexists _, _
      iframe
      ipureintro
      refine ⟨⟨by word, by word⟩, ?_⟩
      rw [show (sint.Z (n + W64 1)).toNat = (sint.Z n).toNat + 1 by word]
      exact hnext
  · have Hend : (sint.Z n).toNat = hs.length := by word
    rw [Hend, List.take_length] at Hpre
    try wp_auto
    iapply HΦ
    iframe
    ipureintro
    simp [_root_.Daemon.above, Hpre]

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial

#print axioms Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.wp_stepping_above
