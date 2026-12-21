import Legion.Statements.Workflow.PrName
import Legion.Proof.Daemon.Lits
import Legion.Proof.Workflow.Decimal
import Legion.Proof.Workflow.SprintfPrName
import Legion.GeneratedProof.github_com.sjawhar.legion.daemon.«internal».core.workflow
import Perennial.Proof.fmt.Link
import Perennial.Proof.fmt.PureArgs

noncomputable section
namespace Perennial
open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
namespace github_com.sjawhar.legion.daemon.«internal».core.workflow

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : _root_.Perennial.github_com.sjawhar.legion.daemon.«internal».core.workflow.Assumptions]

/-- The UTF-8 bytes of `Workflow.prName` for every Lean string and signed 64-bit integer. -/
theorem wp_prName (repo : String) (number : Int64) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.legion.daemon.«internal».core.workflow ∗
       isPkgInit (PROP := IProp GF) pkg_id.fmt }}
      (App (App (Val (@! prName)) (Val #(stringToGoString repo))) (Val #(number.toBitVec)))
    {{ (r : GoString), RET #r; ⌜r = stringToGoString (_root_.Workflow.prName repo number)⌝ }} := by
  wp_start
  wp_auto
  wp_apply wp_slice_literal
  isplitr
  · ipureintro; rfl
  iintro %sl ⟨Hsl, _⟩
  wp_auto
  rw [show go.arrayLiteralSize
      [KeyedElement none (ElementExpression go.any #(interface.mkOk go.string #(stringToGoString repo))),
       KeyedElement none (ElementExpression go.any #(interface.mkOk go.int64 #number.toBitVec))] = 2 from rfl]
  wp_apply (wp_sprintf_prName (stringToGoString repo) number.toBitVec
    (slice.mk sl (W64 2) (W64 2))) $$ [Hsl] as %r ⟨_, %Hr⟩
  · iframe
  iapply HΦ
  ipureintro
  rw [Hr]
  simp only [_root_.Workflow.prName, goString_append]
  change stringToGoString repo ++ go!"#" ++ fmt.decimal number.toInt =
    stringToGoString repo ++ stringToGoString "#" ++ stringToGoString (toString number)
  simp only [lit_hash, ← decimal_Int64, sint.Z, Int64.toInt]

end proof
end github_com.sjawhar.legion.daemon.«internal».core.workflow
end Perennial
