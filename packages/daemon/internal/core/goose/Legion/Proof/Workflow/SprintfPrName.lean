import Perennial.Proof.fmt.Link
import Perennial.Proof.fmt.PureArgs

noncomputable section
namespace Perennial
open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : fmt.Assumptions]

theorem wp_sprintf_prName (repo : GoString) (number : w64) (sl : GoSlice) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
       sl ↦* [interface.mkOk go.string #repo, interface.mkOk go.int64 #number] }}
      (App (App (Val (@! fmt.Sprintf)) (Val #(go!"%s#%d"))) (Val #sl))
    {{ (r : GoString), RET #r;
       sl ↦* [interface.mkOk go.string #repo, interface.mkOk go.int64 #number] ∗
       ⌜r = repo ++ go!"#" ++ fmt.decimal (sint.Z number)⌝ }} := by
  let ps : List fmt.Piece := [.dir none fmt.verb_s, .lit go!"#", .dir none fmt.verb_d]
  let xs := [interface.mkOk go.string #repo, interface.mkOk go.int64 #number]
  let args : List fmt.Arg := [.str repo, .int (sint.Z number)]
  have he : go!"%s#%d" = fmt.encode ps := by dsimp [ps]; fmt_encode
  have hf : fmt.Fits ps args := by dsimp [ps, args]; fmt_fits
  have hp : fmt.PureArgs xs args := by dsimp [xs, args]; fmt_pure
  have hn : fmt.NoQuote ps := by dsimp [ps]; fmt_noquote
  iintro %Φ ⟨#Hpkg, Hsl⟩ HΦ
  iapply (fmt.Sprintf_pure_of fmt.wp_Sprintf _ ps sl xs args (DFrac.own 1) he hf hp) $$ [Hsl]
  · iframe
    iexact Hpkg
  inext
  iintro %r ⟨Hsl, %Hout⟩
  iapply HΦ
  iframe
  ipureintro
  have heq := Hout.2 hn
  simpa [ps, args, fmt.render, fmt.dirOutFn, fmt.verb_s, fmt.verb_d, fmt.verb_x,
    fmt.decimalPad_zero] using heq

end proof
end Perennial
