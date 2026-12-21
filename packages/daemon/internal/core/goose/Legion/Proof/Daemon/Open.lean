import Legion.Statements.Daemon.Table
import Legion.Proof.Daemon.Budget
import Legion.Proof.Daemon.Work
import Legion.Proof.Daemon.Above
import Legion.Proof.Daemon.Raise
import Legion.Proof.Daemon.Emit

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

section rel
variable [GooseExts]

theorem limitsToGo_holds (l : _root_.Daemon.Limits) : LimitsHolds (limitsToGo l) l :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

end rel

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.daemon.Assumptions]

/-- The entries, highest rows, effect counter and appended effects from `Daemon.stepOpen`. -/
theorem wp_stepping_open (st : Loc) (esl hsl es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (lm : _root_.Daemon.Limits) (at_ : Int64)
    (om : _root_.Core.Open) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon ∗
        st.[stepping, go!"t"].[Table, go!"Entries"] ↦ esl ∗ esl ↦* (t.entries.map entryToGo) ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ hsl ∗ hsl ↦* (t.highest.map highestToGo) ∗
        st.[stepping, go!"t"].[Table, go!"LastEffect"] ↦ t.lastEffect.toBitVec ∗
        st.[stepping, go!"effects"] ↦ es ∗ es ↦* (effs.map effectToGo) ∗
        ownSliceCap TableEffect es (DFrac.own 1) }}
      (App (App (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"open"))
        (Val #(limitsToGo lm))) (Val #at_.toBitVec)) (Val #(openToGo om)))
    {{ (esl' hsl' es' : GoSlice), RET #();
        st.[stepping, go!"t"].[Table, go!"Entries"] ↦ esl' ∗
        esl' ↦* ((_root_.Daemon.stepOpen lm t at_ om).1.entries.map entryToGo) ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ hsl' ∗
        hsl' ↦* ((_root_.Daemon.stepOpen lm t at_ om).1.highest.map highestToGo) ∗
        st.[stepping, go!"t"].[Table, go!"LastEffect"] ↦
          (_root_.Daemon.stepOpen lm t at_ om).1.lastEffect.toBitVec ∗
        st.[stepping, go!"effects"] ↦ es' ∗
        es' ↦* ((effs ++ (_root_.Daemon.stepOpen lm t at_ om).2).map effectToGo) ∗
        ownSliceCap TableEffect es' (DFrac.own 1) }} := by
  wp_start as ⟨HE, HEs, HH, HHs, Hle, Hes, Hsl, Hcap⟩
  wp_auto
  wp_apply (wp_stepping_above st hsl (DFrac.own 1) t.highest (_root_.Daemon.openID om))
    $$ [HH HHs] as %b ⟨%Hb, HH, HHs⟩
  · iframe; ipureintro; rfl
  subst Hb
  cases ha : _root_.Daemon.above t.highest (_root_.Daemon.openID om)
  · have hso : _root_.Daemon.stepOpen lm t at_ om = (t, []) := by
      simp [_root_.Daemon.stepOpen, ha]
    try simp only [Bool.not_false]
    wp_auto
    iapply HΦ
    simp only [hso, List.append_nil]
    iframe
  · try simp only [Bool.not_true]
    wp_auto
    wp_if_destruct
    · wp_method_call
      wp_auto
      wp_apply (wp_Limits_Work (limitsToGo lm) lm (limitsToGo_holds lm) om.workLimit)
        as %r %ok %Hwork
      have hu : om.until = 0 := Int64.toBitVec.inj Hif
      have hr := congrArg Prod.fst Hwork
      have hok := congrArg Prod.snd Hwork
      cases ok with
      | false =>
        have hw : (lm.work om.workLimit).2 = false := hok.symm
        wp_auto
        wp_apply (wp_stepping_emit st es t effs
          { kind := "refuse_open", ref := _root_.Daemon.openID om } _) $$ [Hle Hes Hsl Hcap]
          as %es' ⟨Hle, Hes, Hsl, Hcap⟩
        · iframe; ipureintro
          simp [effectToGo, idToGo, _root_.Daemon.openID, lit_refuse_open, lit_empty]
        iapply HΦ
        simp [_root_.Daemon.stepOpen, ha, hu, hw, _root_.Daemon.emit, List.map_append]
        iframe
      | true =>
        have hw : (lm.work om.workLimit).2 = true := hok.symm
        have hr' : r = (lm.work om.workLimit).1.toBitVec := hr
        subst r
        wp_auto
        wp_method_call
        wp_auto
        wp_apply (wp_Limits_Budget (limitsToGo lm) lm (limitsToGo_holds lm)) as %budget %Hb
        subst budget
        wp_apply (slices.Clone.wp_proof (V := Entry) esl (DFrac.own 1) (t.entries.map entryToGo))
          $$ [$HEs] as %copy ⟨HEs, Hcopy, Hcopycap, %Hnil⟩
        wp_apply wp_slice_literal
        isplitr
        · ipureintro; rfl
        iintro %one ⟨Hone, _⟩
        wp_auto
        wp_apply wp_slice_append $$ [Hcopy Hcopycap Hone] with %entries' ⟨Hentries', Hentriescap, _⟩
        · iframe
        try wp_auto
        wp_apply (wp_stepping_raise st hsl (DFrac.own 1) t.highest (_root_.Daemon.openID om) _)
          $$ [HH HHs] as %hsl' ⟨HH, HHs, HHs', Hhcap⟩
        · iframe; ipureintro; rfl
        let w := at_ + (lm.work om.workLimit).1
        let aWork : _root_.Daemon.TableEffect :=
          { kind := "ask_point", ref := _root_.Daemon.openID om,
            point := _root_.Daemon.pointWork, at_ := w }
        wp_apply (wp_stepping_emit st es t effs aWork _) $$ [Hle Hes Hsl Hcap]
          as %es1 ⟨Hle, Hes, Hsl, Hcap⟩
        · iframe; ipureintro
          simp [w, aWork, effectToGo, idToGo, _root_.Daemon.openID,
            _root_.Daemon.pointWork, lit_ask_point, lit_work, lit_empty]
        let r1 := _root_.Daemon.emit t effs aWork
        let aAlert : _root_.Daemon.TableEffect :=
          { kind := "ask_point", ref := _root_.Daemon.openID om,
            point := _root_.Daemon.pointAlert, at_ := w + lm.budget - 2 * lm.runner }
        wp_apply (wp_stepping_emit st es1 r1.1 r1.2 aAlert _) $$ [Hle Hes Hsl Hcap]
          as %es2 ⟨Hle, Hes, Hsl, Hcap⟩
        · iframe; ipureintro
          simp [w, aAlert, effectToGo, idToGo, _root_.Daemon.openID,
            _root_.Daemon.pointAlert, lit_ask_point, lit_alert, lit_empty]
        let r2 := _root_.Daemon.emit r1.1 r1.2 aAlert
        let aOutage : _root_.Daemon.TableEffect :=
          { kind := "ask_point", ref := _root_.Daemon.openID om,
            point := _root_.Daemon.pointOutage, at_ := w + lm.budget - lm.runner }
        wp_apply (wp_stepping_emit st es2 r2.1 r2.2 aOutage _) $$ [Hle Hes Hsl Hcap]
          as %es3 ⟨Hle, Hes, Hsl, Hcap⟩
        · iframe; ipureintro
          simp [w, aOutage, effectToGo, idToGo, _root_.Daemon.openID,
            _root_.Daemon.pointOutage, lit_ask_point, lit_outage, lit_empty]
        have ha' : _root_.Daemon.above t.highest ⟨om.kind, om.subject, om.episode⟩ = true := by
          simpa [_root_.Daemon.openID] using ha
        iapply HΦ
        simp [_root_.Daemon.stepOpen, ha', hu, hw, _root_.Daemon.newEntry, _root_.Daemon.emit,
          _root_.Daemon.openID, _root_.Daemon.pointWork, _root_.Daemon.pointAlert,
          _root_.Daemon.pointOutage, w, r1, r2, aWork, aAlert, aOutage, List.map_append,
          List.append_assoc]
        iframe
        iExactEq Hentries'
        rfl
    · have hu : om.until ≠ 0 := fun h => Hif (h ▸ rfl)
      wp_method_call
      wp_auto
      wp_apply (wp_Limits_Budget (limitsToGo lm) lm (limitsToGo_holds lm)) as %budget %Hb
      subst budget
      wp_apply (slices.Clone.wp_proof (V := Entry) esl (DFrac.own 1) (t.entries.map entryToGo))
        $$ [$HEs] as %copy ⟨HEs, Hcopy, Hcopycap, %Hnil⟩
      wp_apply wp_slice_literal
      isplitr
      · ipureintro; rfl
      iintro %one ⟨Hone, _⟩
      wp_auto
      wp_apply wp_slice_append $$ [Hcopy Hcopycap Hone] with %entries' ⟨Hentries', Hentriescap, _⟩
      · iframe
      try wp_auto
      wp_apply (wp_stepping_raise st hsl (DFrac.own 1) t.highest (_root_.Daemon.openID om) _)
        $$ [HH HHs] as %hsl' ⟨HH, HHs, HHs', Hhcap⟩
      · iframe; ipureintro; rfl
      let aWork : _root_.Daemon.TableEffect :=
        { kind := "ask_point", ref := _root_.Daemon.openID om,
          point := _root_.Daemon.pointWork, at_ := om.until }
      wp_apply (wp_stepping_emit st es t effs aWork _) $$ [Hle Hes Hsl Hcap]
        as %es1 ⟨Hle, Hes, Hsl, Hcap⟩
      · iframe; ipureintro
        simp [aWork, effectToGo, idToGo, _root_.Daemon.openID,
          _root_.Daemon.pointWork, lit_ask_point, lit_work, lit_empty]
      let r1 := _root_.Daemon.emit t effs aWork
      let aAlert : _root_.Daemon.TableEffect :=
        { kind := "ask_point", ref := _root_.Daemon.openID om,
          point := _root_.Daemon.pointAlert, at_ := om.until + lm.budget - 2 * lm.runner }
      wp_apply (wp_stepping_emit st es1 r1.1 r1.2 aAlert _) $$ [Hle Hes Hsl Hcap]
        as %es2 ⟨Hle, Hes, Hsl, Hcap⟩
      · iframe; ipureintro
        simp [aAlert, effectToGo, idToGo, _root_.Daemon.openID,
          _root_.Daemon.pointAlert, lit_ask_point, lit_alert, lit_empty]
      let r2 := _root_.Daemon.emit r1.1 r1.2 aAlert
      let aOutage : _root_.Daemon.TableEffect :=
        { kind := "ask_point", ref := _root_.Daemon.openID om,
          point := _root_.Daemon.pointOutage, at_ := om.until + lm.budget - lm.runner }
      wp_apply (wp_stepping_emit st es2 r2.1 r2.2 aOutage _) $$ [Hle Hes Hsl Hcap]
        as %es3 ⟨Hle, Hes, Hsl, Hcap⟩
      · iframe; ipureintro
        simp [aOutage, effectToGo, idToGo, _root_.Daemon.openID,
          _root_.Daemon.pointOutage, lit_ask_point, lit_outage, lit_empty]
      have ha' : _root_.Daemon.above t.highest ⟨om.kind, om.subject, om.episode⟩ = true := by
        simpa [_root_.Daemon.openID] using ha
      iapply HΦ
      simp [_root_.Daemon.stepOpen, ha', hu, _root_.Daemon.newEntry, _root_.Daemon.emit,
        _root_.Daemon.openID, _root_.Daemon.pointWork, _root_.Daemon.pointAlert,
        _root_.Daemon.pointOutage, r1, r2, aWork, aAlert, aOutage, List.map_append,
        List.append_assoc]
      iframe
      iExactEq Hentries'
      rfl

end proof

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
