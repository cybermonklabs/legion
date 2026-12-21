import Legion.Proof.Daemon.Budget
import Legion.Proof.Daemon.Work
import Legion.Proof.Daemon.Above
import Legion.Proof.Daemon.Raise
import Legion.Proof.Daemon.Emit

/-!
`func (st *stepping) open(l Limits, at core.Time, o core.Open)` of legion's
`internal/core/daemon/table.go:311` (origin/main e8e1d26), as Goose translates it, does what
`Daemon.stepOpen` of `Cores.Daemon.Table` does. Its proof uses the proved specs of the functions it
calls (`above`, `Work`, `Budget`, `raise`, `emit`, `slices.Clone`) rather than their code.
-/

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.internal.core.daemon

section rel
variable [GooseExts]

/-- The Go `core.Open` that holds the Cores `Core.Open` `o`. -/
abbrev openToGo (o : _root_.Core.Open) : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.Open :=
  ⟨stringToGoString o.kind, stringToGoString o.subject, o.episode.toBitVec, stringToGoString o.owner,
    stringToGoString o.workLimit, o.until.toBitVec⟩

/-- The Go `daemon.Limits` that holds the Cores `Daemon.Limits` `l`. -/
abbrev limitsToGo (l : _root_.Daemon.Limits) : Limits :=
  ⟨l.runner.toBitVec, l.turn.toBitVec, l.start.toBitVec, l.workStart.toBitVec, l.workDeliver.toBitVec⟩

/-- The Go `daemon.Entry` that holds the Cores `Daemon.Entry` `e`. -/
abbrev entryToGo (e : _root_.Daemon.Entry) : Entry :=
  ⟨idToGo e.id, stringToGoString e.owner, e.created.toBitVec, e.workPoint.toBitVec,
    e.alertPoint.toBitVec, e.outagePoint.toBitVec, e.deadline.toBitVec, e.workDue, e.ownerTold,
    e.alerted, e.outage.toBitVec⟩

theorem limitsToGo_holds (l : _root_.Daemon.Limits) : LimitsHolds (limitsToGo l) l :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

end rel

theorem emit_snd_append (t : _root_.Daemon.Table) (effs : List _root_.Daemon.TableEffect)
    (a : _root_.Daemon.TableEffect) :
    (_root_.Daemon.emit t effs a).2 = effs ++ (_root_.Daemon.emit t [] a).2 := by
  simp [_root_.Daemon.emit]

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.Assumptions]

/-- For every Cores table `t`, effects `effs`, limits `lm`, time `at_` and open `om`: where the
fields of `*st` hold `t`'s entries, highest rows and last effect and `effs`, the Go call
`st.open(l, at, o)` on the Go values that hold `lm`, `at_` and `om` returns without panicking and
leaves in those fields what `Daemon.stepOpen lm t at_ om` returns, its effects after `effs`. -/
theorem wp_stepping_open (st : Loc) (esl hsl es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (lm : _root_.Daemon.Limits) (at_ : Int64)
    (om : _root_.Core.Open) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon ∗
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
      done
    · done

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial
