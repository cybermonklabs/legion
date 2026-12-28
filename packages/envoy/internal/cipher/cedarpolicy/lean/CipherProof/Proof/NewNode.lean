/-
cedar-go's `NewNode` (`x/exp/ast/node.go`): the premise `MakesNode`, of the Go's own function and with no
premise.
-/
module

public import CipherProof.Proof.PolicyRowEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode

section newnode
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

theorem newNode_makes : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode) := by
  intro g
  wp_start
  wp_auto
  iapply HΦ
  ipureintro
  rfl

end newnode

end Perennial.CipherBridge
