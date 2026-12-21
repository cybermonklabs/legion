import Legion.Statements.Daemon.Relations

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

section
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
-- Keep the generated package assumptions as parameters: the proofs need them to unfold Go bodies.

/-- The signed 64-bit result of `Daemon.Limits.budget`. -/
def _root_.Legion.Statements.Daemon.Budget [_packageSem : Assumptions]
    (g : Limits) (m : _root_.Daemon.Limits) (_hgm : LimitsHolds g m) : Prop :=
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon }}
      (App (Val (g @!! Limits.ty @!! go!"Budget")) (Val #()))
    {{ (r : w64), RET #r; ⌜r = (_root_.Daemon.Limits.budget m).toBitVec⌝ }}

/-- The time and success flag from `Daemon.Limits.work`, including unrecognized bounds. -/
def _root_.Legion.Statements.Daemon.Work [_packageSem : Assumptions]
    (g : Limits) (m : _root_.Daemon.Limits) (_hgm : LimitsHolds g m) (b : String) : Prop :=
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon }}
      (App (Val (g @!! Limits.ty @!! go!"Work")) (Val #(stringToGoString b)))
    {{ (r : w64) (ok : Bool), RET (PairV #r #ok);
        ⌜(r, ok) = ((m.work b).1.toBitVec, (m.work b).2)⌝ }}

/-- The Boolean from `Daemon.above`, preserving the highest rows. -/
def _root_.Legion.Statements.Daemon.Above [_packageSem : Assumptions]
    (st : Loc) (sl : GoSlice) (dq : DFrac)
    (hs : List _root_.Daemon.Highest) (idm : _root_.Daemon.ID) (idg : ID) : Prop :=
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon ∗
        ⌜idg = idToGo idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦{dq} sl ∗ sl ↦*{dq} (hs.map highestToGo) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"above")) (Val #idg))
    {{ (b : Bool), RET #b; ⌜b = _root_.Daemon.above hs idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦{dq} sl ∗ sl ↦*{dq} (hs.map highestToGo) }}

/-- The highest rows from `Daemon.setHighest`, preserving the old slice contents. -/
def _root_.Legion.Statements.Daemon.Raise [_packageSem : Assumptions]
    (st : Loc) (sl : GoSlice) (dq : DFrac)
    (hs : List _root_.Daemon.Highest) (idm : _root_.Daemon.ID) (idg : ID) : Prop :=
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon ∗
        ⌜idg = idToGo idm⌝ ∗
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl ∗ sl ↦*{dq} (hs.map highestToGo) }}
      (App (Val (st @!! go.GoType.PointerType stepping.ty @!! go!"raise")) (Val #idg))
    {{ (sl' : GoSlice), RET #();
        st.[stepping, go!"t"].[Table, go!"Highest"] ↦ sl' ∗ sl ↦*{dq} (hs.map highestToGo) ∗
        sl' ↦* ((_root_.Daemon.setHighest idm.kind idm.subject idm.episode hs).map highestToGo) ∗
        ownSliceCap Highest sl' (DFrac.own 1) }}

/-- The effect counter and appended effects from `Daemon.emit`. -/
def _root_.Legion.Statements.Daemon.Emit [_packageSem : Assumptions]
    (st : Loc) (es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (a : _root_.Daemon.TableEffect) (ag : TableEffect) : Prop :=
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
        ownSliceCap TableEffect es' (DFrac.own 1) }}

/-- The entries, highest rows, effect counter and appended effects from `Daemon.stepOpen`. -/
def _root_.Legion.Statements.Daemon.Open [_packageSem : Assumptions]
    (st : Loc) (esl hsl es : GoSlice) (t : _root_.Daemon.Table)
    (effs : List _root_.Daemon.TableEffect) (lm : _root_.Daemon.Limits) (at_ : Int64)
    (om : _root_.Core.Open) : Prop :=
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
        ownSliceCap TableEffect es' (DFrac.own 1) }}

end

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
