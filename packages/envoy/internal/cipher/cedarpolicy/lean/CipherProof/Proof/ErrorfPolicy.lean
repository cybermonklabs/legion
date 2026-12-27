/-
The error that `compile` makes when a policy row's effect is not its text's (`snapshot.go:86`).
-/
module

public import CipherProof.Proof.ErrorfRows

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode

section policy
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]

theorem errorf_policy_effect (id row effect : GoString) :
    ErrorfIsError (GF := GF) go!"policy %q: row effect %q disagrees with %s"
      [interface.mkOk go.string #id, interface.mkOk go.string #row, interface.mkOk go.string #effect] := by
  refine errorfIsError_of_fits [.lit go!"policy ", .dir none fmt.verb_q, .lit go!": row effect ", .dir none fmt.verb_q,
    .lit go!" disagrees with ", .dir none fmt.verb_s] [.str id, .str row, .str effect]
    (by decide +kernel) ?_ (by simp) rfl ?_
  · exact .lit _ _ _ (by decide +kernel) (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl))) (.lit _ _ _ (by decide +kernel)
      (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl))) (.lit _ _ _ (by decide +kernel)
        (.dir _ _ _ _ _ (Or.inl rfl) .nil)))))
  · simp only [BigSepL2.bigSepL2_cons, fmt.isArg]
    iintro
    isplitr
    · ipureintro; rfl
    isplitr
    · ipureintro; rfl
    isplitr
    · ipureintro; rfl
    iapply BigSepL2.bigSepL2_nil.2
    itrivial

end policy

end Perennial.CipherBridge
