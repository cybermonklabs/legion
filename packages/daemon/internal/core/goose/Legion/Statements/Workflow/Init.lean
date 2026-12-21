import Legion.Statements.Workflow.CoreInit
import Legion.GeneratedProof.github_com.sjawhar.legion.daemon.«internal».core.workflow
import Perennial.Proof.slices.Base
import Perennial.Proof.fmt.Base
import Perennial.Proof.strings.Base
import Perennial.Proof.time.Base

noncomputable section
namespace Perennial
open Iris Iris.BI Iris.ProgramLogic Iris.Std
namespace github_com.sjawhar.legion.daemon.«internal».core.workflow

section init
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.workflow.Assumptions]

instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.workflow :=
  define_is_pkg_init iprop(True)
instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.workflow :=
  build_get_is_pkg_init_wf

end init
end github_com.sjawhar.legion.daemon.«internal».core.workflow
end Perennial
