import Legion.GeneratedProof.github_com.sjawhar.legion.daemon.«internal».core

noncomputable section
namespace Perennial
open Iris Iris.BI Iris.ProgramLogic Iris.Std
namespace github_com.sjawhar.legion.daemon.«internal».core

section init
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.Assumptions]

instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core :=
  define_is_pkg_init iprop(True)
instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core :=
  build_get_is_pkg_init_wf

end init
end github_com.sjawhar.legion.daemon.«internal».core
end Perennial
