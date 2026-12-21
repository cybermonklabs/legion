import Legion.GeneratedProof.github_com.sjawhar.legion.daemon.internal.core.daemon
import Perennial.Proof.slices.Base
import Cores.Daemon.Table

/-!
The shared part of the proofs that Goose's translation of legion's `internal/core/daemon` returns
what the Cores copy (`Cores.Daemon.Table`) returns: the two packages' `isPkgInit`, and the relation
between a Go value and the Cores value it holds.
-/

noncomputable section

namespace Perennial

open Iris Iris.BI Iris.ProgramLogic Iris.Std

namespace github_com.sjawhar.legion.daemon.internal.core

section init
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.Assumptions]

instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core :=
  define_is_pkg_init iprop(True)
instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core :=
  build_get_is_pkg_init_wf

end init

end github_com.sjawhar.legion.daemon.internal.core

namespace github_com.sjawhar.legion.daemon.internal.core.daemon

section init
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.internal.core.daemon.Assumptions]

instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon :=
  define_is_pkg_init iprop(True)
instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.internal.core.daemon :=
  build_get_is_pkg_init_wf

end init

section rel
variable [GooseExts]

/-- A Go `daemon.Limits` holds the Cores `Daemon.Limits` `m`: each `int64` field has the same
64 bits (`core.Time` is `w64` in Goose and `Int64` in Cores). -/
def LimitsHolds (g : Limits) (m : _root_.Daemon.Limits) : Prop :=
  g.Runner' = m.runner.toBitVec ∧ g.Turn' = m.turn.toBitVec ∧ g.Start' = m.start.toBitVec ∧
    g.WorkStart' = m.workStart.toBitVec ∧ g.WorkDeliver' = m.workDeliver.toBitVec

/-- Every Go `daemon.Limits` holds some Cores `Daemon.Limits`, so a theorem over all related
pairs covers every input the Go accepts. -/
theorem LimitsHolds.total (g : Limits) : ∃ m, LimitsHolds g m :=
  ⟨{ runner := Int64.ofBitVec g.Runner', turn := Int64.ofBitVec g.Turn',
     start := Int64.ofBitVec g.Start', workStart := Int64.ofBitVec g.WorkStart',
     workDeliver := Int64.ofBitVec g.WorkDeliver' },
   rfl, rfl, rfl, rfl, rfl⟩

end rel

end github_com.sjawhar.legion.daemon.internal.core.daemon

end Perennial
