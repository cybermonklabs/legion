import Legion.Proof.Daemon.Init

/-!
`func (l Limits) Budget() core.Time` of legion's `internal/core/daemon/table.go:89` (origin/main
e8e1d26), as Goose translates it, returns `Daemon.Limits.budget` of `Cores.Daemon.Table`.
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

/-- For every Go `Limits` value `g` and the Cores `Limits` `m` it holds, the Go call `g.Budget()`
returns, without panicking, the 64 bits of `Daemon.Limits.budget m`. -/
theorem wp_Limits_Budget (g : Limits) (m : _root_.Daemon.Limits) (hgm : LimitsHolds g m) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon }}
      (App (Val (g @!! Limits.ty @!! go!"Budget")) (Val #()))
    {{ (r : w64), RET #r; ⌜r = (_root_.Daemon.Limits.budget m).toBitVec⌝ }} := by
  obtain ⟨hr, ht, hs, -, -⟩ := hgm
  wp_start
  wp_auto
  iapply HΦ
  ipureintro
  rw [hr, ht, hs]
  rfl

end proof

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial

#print axioms Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.wp_Limits_Budget
