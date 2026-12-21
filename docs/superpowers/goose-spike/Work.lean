import Legion.Proof.Daemon.Init
import Legion.Proof.Daemon.Lits

/-!
`func (l Limits) Work(b core.Bound) (core.Time, bool)` of legion's
`internal/core/daemon/table.go:76` (origin/main e8e1d26), as Goose translates it, returns
`Daemon.Limits.work` of `Cores.Daemon.Table`.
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

/-- For every Go `Limits` value `g` and the Cores `Limits` `m` it holds, and every Cores string `b`,
the Go call `g.Work(b')` on the UTF-8 bytes `b'` of `b` returns, without panicking, the pair
`Daemon.Limits.work m b`. -/
theorem wp_Limits_Work (g : Limits) (m : _root_.Daemon.Limits) (hgm : LimitsHolds g m)
    (b : String) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon }}
      (App (Val (g @!! Limits.ty @!! go!"Work")) (Val #(stringToGoString b)))
    {{ (r : w64) (ok : Bool), RET (PairV #r #ok);
        ⌜(r, ok) = ((m.work b).1.toBitVec, (m.work b).2)⌝ }} := by
  obtain ⟨-, -, -, hws, hwd⟩ := hgm
  have hsd : ("deliver" : String) ≠ "start" := fun h => by
    have h' := congrArg stringToGoString h
    rw [lit_deliver, lit_start] at h'
    exact absurd h' (by decide)
  wp_start
  wp_auto
  wp_if_destruct
  · have hb : b = "start" := stringToGoString_inj (Hif.trans lit_start.symm)
    iapply HΦ
    ipureintro
    simp [_root_.Daemon.Limits.work, Core.StartBound, hb, hws]
  · have h1 : b ≠ "start" := fun h => Hif (h ▸ lit_start)
    wp_if_destruct
    · have hb : b = "deliver" := stringToGoString_inj (Hif.trans lit_deliver.symm)
      iapply HΦ
      ipureintro
      simp [_root_.Daemon.Limits.work, Core.StartBound, Core.DeliverBound, hb, hsd, hwd]
    · have h2 : b ≠ "deliver" := fun h => Hif (h ▸ lit_deliver)
      iapply HΦ
      ipureintro
      simp [_root_.Daemon.Limits.work, Core.StartBound, Core.DeliverBound, h1, h2]

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial

#print axioms Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.wp_Limits_Work
