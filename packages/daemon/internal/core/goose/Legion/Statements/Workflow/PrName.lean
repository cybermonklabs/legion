import Legion.Statements.Workflow.Init
import Cores.Workflow.Review
import Perennial.Std.ByteString

noncomputable section
namespace Perennial
open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
namespace github_com.sjawhar.legion.daemon.«internal».core.workflow

section
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
-- Keep the generated package assumptions as a parameter: the proof needs them to unfold the Go body.

/-- The UTF-8 bytes of `Workflow.prName` for every Lean string and signed 64-bit integer. -/
def _root_.Legion.Statements.Workflow.PrName [_packageSem : Assumptions]
    (repo : String) (number : Int64) : Prop :=
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.workflow ∗
       isPkgInit (PROP := IProp GF) pkg_id.fmt }}
      (App (App (Val (@! prName)) (Val #(stringToGoString repo))) (Val #(number.toBitVec)))
    {{ (r : GoString), RET #r; ⌜r = stringToGoString (_root_.Workflow.prName repo number)⌝ }}

end
end github_com.sjawhar.legion.daemon.«internal».core.workflow
end Perennial
