import Legion.Proof.Daemon.RaiseRel
import Perennial.Proof.slices.Clone

/-! Not a result: each `done` fails on purpose, so the build log prints the goal it stops at. -/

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

theorem probe_raise (st : Loc) (sl : GoSlice) (dq : DFrac)
    (hs : List _root_.Daemon.Highest) (idm : _root_.Daemon.ID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl ∗ sl ↦*{dq} (hs.map highestToGo) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"raise")) (Val #(idToGo idm)))
    {{ (sl' : GoSlice), RET #();
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl' ∗ sl ↦*{dq} (hs.map highestToGo) ∗
        sl' ↦* ((_root_.Daemon.setHighest idm.kind idm.subject idm.episode hs).map highestToGo) ∗
        ownSliceCap Highest sl' (DFrac.own 1) }} := by
  wp_start as ⟨Hst, Hs⟩
  wp_auto
  wp_apply (slices.Clone.wp_proof (V := Highest)) $$ [Hs] as %hl ⟨Hs, Hhl, Hcap, %Hnil⟩
  done

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial
