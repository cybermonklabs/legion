import Legion.Statements.Daemon.Table

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

section rel
variable [GooseExts]

/-- Every Go `daemon.Limits` holds some Cores `Daemon.Limits`, so a theorem over all related
pairs covers every input the Go accepts. -/
theorem LimitsHolds.total (g : Limits) : ∃ m, LimitsHolds g m :=
  ⟨{ runner := Int64.ofBitVec g.Runner', turn := Int64.ofBitVec g.Turn',
     start := Int64.ofBitVec g.Start', workStart := Int64.ofBitVec g.WorkStart',
     workDeliver := Int64.ofBitVec g.WorkDeliver' },
   rfl, rfl, rfl, rfl, rfl⟩

end rel

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.daemon.Assumptions]

/-- The signed 64-bit result of `Daemon.Limits.budget`. -/
theorem wp_Limits_Budget (g : Limits) (m : _root_.Daemon.Limits) (hgm : LimitsHolds g m) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.daemon }}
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

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
