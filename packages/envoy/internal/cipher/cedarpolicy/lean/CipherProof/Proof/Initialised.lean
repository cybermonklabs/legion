/-
The initialisers of cedar-go's `internal`, `types` and `x/exp/ast`, with no premise about another
package. `Proof/CedarInternal.lean` and `Proof/CedarTypes.lean` leave them with `fmt`'s, and here that
is the theorem about the translation of Go 1.27.3's `fmt`.

What stays assumed is what Perennial's proofs of `errors`, `reflect` and `time` assume: its models of
reflection and of the clock, which each theorem names as instances.
-/
module

public import CipherProof.Proof.CedarTypes
public import Perennial.Proof.fmt.LinkGo127

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section initialised
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [internal_sem : github_com.cedar_policy.cedar_go.«internal».Assumptions]
variable [fmt_sem : fmt.Assumptions] [time_sem : time.Assumptions] [errors_sem : errors.Assumptions]

theorem cedarGoInternal_initialised [HasExt reflectExt] :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.internal
      github_com.cedar_policy.cedar_go.«internal».initialize' :=
  fun g Hinit => cedarGoInternal_wp_initialize' g Hinit fmt.wp_initialize'

theorem cedarGoTypes_initialised [ExtSemantics clockExt] [ClockSemOk] [HasExt clockExt] [HasExt reflectExt] :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.types
      github_com.cedar_policy.cedar_go.types.initialize' :=
  cedarGoTypes_initialises fmt.wp_initialize'

theorem ast_initialised [ExtSemantics clockExt] [ClockSemOk] [HasExt clockExt] [HasExt reflectExt]
    [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions] :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast
      github_com.cedar_policy.cedar_go.x.exp.ast.initialize' :=
  ast_initialises fmt.wp_initialize'

end initialised

end Perennial.CipherBridge
