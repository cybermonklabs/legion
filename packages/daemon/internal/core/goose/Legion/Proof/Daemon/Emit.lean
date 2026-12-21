import Legion.Statements.Daemon.Table
import Legion.Proof.Daemon.HighestRel

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.daemon.Assumptions]

/-- The effect counter and appended effects from `Daemon.emit`. -/
theorem wp_stepping_emit (st : Loc) (es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (a : _root_.Daemon.TableEffect) (ag : TableEffect) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon ∗
        ⌜ag = effectToGo a⌝ ∗
        st.[stepping, go!"t"].[Table, go!"LastEffect"] ↦ t.lastEffect.toBitVec ∗
        st.[stepping, go!"effects"] ↦ es ∗ es ↦* (effs.map effectToGo) ∗
        ownSliceCap TableEffect es (DFrac.own 1) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"emit")) (Val #ag))
    {{ (es' : GoSlice), RET #();
        st.[stepping, go!"t"].[Table, go!"LastEffect"] ↦
          (_root_.Daemon.emit t effs a).1.lastEffect.toBitVec ∗
        st.[stepping, go!"effects"] ↦ es' ∗ es' ↦* ((_root_.Daemon.emit t effs a).2.map effectToGo) ∗
        ownSliceCap TableEffect es' (DFrac.own 1) }} := by
  wp_start as ⟨%hag, Hle, Hes, Hsl, Hcap⟩
  subst hag
  wp_auto
  wp_apply wp_slice_literal
  isplitr
  · ipureintro; rfl
  iintro %sl2 ⟨Hsl2, _⟩
  wp_auto
  wp_apply wp_slice_append $$ [Hsl Hcap Hsl2] with %es' ⟨Hsl', Hcap', _⟩
  · iframe
  try wp_auto
  iapply HΦ
  iframe
  simp only [_root_.Daemon.emit, List.map_append, List.map_cons, List.map_nil]
  iExactEq Hsl'
  rfl

end proof

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
