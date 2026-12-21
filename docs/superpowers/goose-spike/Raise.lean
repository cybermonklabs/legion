import Legion.Proof.Daemon.RaiseRel
import Perennial.Proof.slices.Clone

/-!
`func (st *stepping) raise(id ID)` of legion's `internal/core/daemon/table.go:299` (origin/main
e8e1d26), as Goose translates it, leaves in `st.t.Highest` the rows `Daemon.setHighest` of
`Cores.Daemon.Table` returns: `slices.Clone`, a range loop that writes a field of one element of
the clone and returns, and an `append` of a struct literal.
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

/-- For every Cores list of `Highest` rows `hs` and Cores `ID` `idm`, the Go call `st.raise(id)`,
where the field `st.t.Highest` holds a slice `sl` whose elements hold `hs` and `id` holds `idm`,
returns without panicking and leaves in that field a new slice whose elements hold
`Daemon.setHighest idm.kind idm.subject idm.episode hs`; `sl` is only read. -/
theorem wp_stepping_raise (st : Loc) (sl : GoSlice) (dq : DFrac)
    (hs : List _root_.Daemon.Highest) (idm : _root_.Daemon.ID) (idg : ID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon ∗
        ⌜idg = idToGo idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl ∗ sl ↦*{dq} (hs.map highestToGo) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"raise")) (Val #idg))
    {{ (sl' : GoSlice), RET #();
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl' ∗ sl ↦*{dq} (hs.map highestToGo) ∗
        sl' ↦* ((_root_.Daemon.setHighest idm.kind idm.subject idm.episode hs).map highestToGo) ∗
        ownSliceCap Highest sl' (DFrac.own 1) }} := by
  wp_start as ⟨%hid, Hst, Hs⟩
  subst hid
  wp_auto
  wp_apply (slices.Clone.wp_proof (V := Highest) sl dq (hs.map highestToGo)) $$ [$Hs]
    as %hl ⟨Hs, Hhl, Hcap, %Hnil⟩
  rename_i ui_ptr
  irename : (ui_ptr ↦ zero_val w64 : IProp GF) => ui
  ihave %Hlen := ownSlice_len $$ Hhl
  simp only [List.length_map] at Hlen
  ihave IH : iprop(∃ (n : w64) (hv : Highest) (uv : w64),
      "i" ∷ i_ptr ↦ n ∗
      "h" ∷ h_ptr ↦ hv ∗
      "ui" ∷ ui_ptr ↦ uv ∗
      "%Hn" ∷ ⌜0 ≤ sint.Z n ∧ sint.Z n ≤ sint.Z hl.len⌝ ∗
      "%Hpre" ∷ ⌜_root_.Daemon.highestOf idm.kind idm.subject (hs.take (sint.Z n).toNat) = none⌝)
    $$ [i h ui]
  · iexists _, _, _
    iframe
    ipureintro
    refine ⟨⟨by word, by word⟩, ?_⟩
    simp [_root_.Daemon.highestOf]
  wp_for IH
  wp_if_destruct
  · have Hb : 0 ≤ sint.Z n ∧ sint.Z n < sint.Z hl.len := ⟨Hn.1, Hif⟩
    have Hlt : (sint.Z n).toNat < hs.length := by word
    obtain ⟨hm, Hhm⟩ : ∃ hm, hs[(sint.Z n).toNat]? = some hm :=
      ⟨_, List.getElem?_eq_getElem Hlt⟩
    have Hx : (hs.map highestToGo)[(sint.Z n).toNat]? = some (highestToGo hm) := by
      simp [Hhm]
    simp only [Hb, _root_.and_self, ↓reduceIte]
    wp_apply wp_load_slice_index hl (sint.Z n) (hs.map highestToGo) (DFrac.own 1)
      (highestToGo hm) Hn.1 $$ [Hhl] with Hhl
    · iframe; ipureintro; exact Hx
    try wp_auto
    wp_if_destruct
    · have hk : hm.kind = idm.kind := stringToGoString_inj Hif
      try wp_auto
      wp_if_destruct
      · have hsub : hm.subject = idm.subject := stringToGoString_inj Hif
        have hset := setHighest_of_take_match (ep := idm.episode) Hpre Hhm ⟨hk, hsub⟩
        icases ownSlice_elem_acc (sint.Z n) (highestToGo hm) hl (DFrac.own 1) _ Hn.1 Hx $$ Hhl
          with ⟨Helem, Hclose⟩
        simp only [Hb, _root_.and_self, ↓reduceIte]
        try wp_auto
        wp_for_post
        iapply HΦ
        iframe
        rw [hset, List.map_set]
        iapply Hclose
        iExactEq Helem
        rfl
      · have hsub : hm.subject ≠ idm.subject := fun h => Hif (congrArg stringToGoString h)
        have hnext := highestOf_take_succ_none Hpre Hhm (fun h => hsub h.2)
        try wp_auto
        wp_for_post
        iframe
        iexists _, _, _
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
      iexists _, _, _
      iframe
      ipureintro
      refine ⟨⟨by word, by word⟩, ?_⟩
      rw [show (sint.Z (n + W64 1)).toNat = (sint.Z n).toNat + 1 by word]
      exact hnext
  · have Hend : (sint.Z n).toNat = hs.length := by word
    rw [Hend, List.take_length] at Hpre
    have hset := setHighest_of_none (ep := idm.episode) Hpre
    try wp_auto
    wp_apply wp_slice_literal
    isplitr
    · ipureintro; rfl
    iintro %sl2 ⟨Hsl2, _⟩
    wp_auto
    wp_apply wp_slice_append $$ [Hhl Hcap Hsl2] with %sl3 ⟨Hhl3, Hcap3, _⟩
    · iframe
    try wp_auto
    iapply HΦ
    iframe
    rw [hset, List.map_append]
    iExactEq Hhl3
    rfl

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial

#print axioms Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.wp_stepping_raise
