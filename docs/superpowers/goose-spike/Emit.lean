import Legion.Proof.Daemon.HighestRel

/-!
`func (st *stepping) emit(e TableEffect)` of legion's `internal/core/daemon/table.go:267` (origin/main
e8e1d26), as Goose translates it, does what `Daemon.emit` of `Cores.Daemon.Table` does: an `int64`
field increment through a pointer, a field write to a struct argument, and an `append` of it.
-/

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.internal.core.daemon

section rel
variable [GooseExts]

/-- The Go `daemon.TableEffect` that holds the Cores `Daemon.TableEffect` `a`. -/
abbrev effectToGo (a : _root_.Daemon.TableEffect) : TableEffect :=
  ⟨a.id.toBitVec, stringToGoString a.kind, idToGo a.ref, stringToGoString a.point, a.at_.toBitVec,
    stringToGoString a.to, a.item.toBitVec⟩

end rel

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.Assumptions]

/-- For every Cores table `t`, effects `effs` and effect `a`: where the field `st.t.LastEffect`
holds `t.lastEffect` and `st.effects` holds a slice whose elements hold `effs`, the Go call
`st.emit(ag)` on the `TableEffect` `ag` that holds `a` returns without panicking, and leaves in those
two fields what `Daemon.emit t effs a` returns: the table's `lastEffect` and the effects. -/
theorem wp_stepping_emit (st : Loc) (es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (a : _root_.Daemon.TableEffect) (ag : TableEffect) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon ∗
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

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial

#print axioms Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.wp_stepping_emit
