/-
One memory of a policy, for every premise of `wp_compile_retains` that speaks of it. The premises are about different
functions, and they meet in `own`, what a policy owns beside its fields, and in `Nodes`, what its conditions' nodes own.
`policyMemory` is one choice of `own`: the arrays behind the action and the resource scope, the annotations and the
conditions, with honest nodes. Here it is shown to give each part out and to take it back.
-/
module

public import CipherProof.Proof.PolicyRowEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section memory
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- An annotation of a policy, `x/exp/ast.AnnotationType`. -/
abbrev Annotation := github_com.cedar_policy.cedar_go.x.exp.ast.AnnotationType

/-- The array of the entities of an `in [...]` scope. Any other scope has none, and gives the nil slice. -/
def ownScopeEntities (g : GoInterface) : IProp GF :=
  iprop(∃ (sl : GoSlice) (dq : DFrac) (ents : List GoEntityUID), (sl ↦*{dq} ents : IProp GF) ∗
    ⌜∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x → x.Entities' = sl⌝)

/-- What `addBounds` asks of `own`: it gives out the entities of the two scopes, and takes them back. -/
def SplitsScopes (own : GoTree → IProp GF) : Prop :=
  ∀ t : GoTree, own t ⊢ ownScopeEntities t.Action' ∗ ownScopeEntities t.Resource' ∗
    (ownScopeEntities t.Action' -∗ ownScopeEntities t.Resource' -∗ own t)

/-- The nodes of the conditions are honest. That is all that the walk over them asks. -/
def honestNodes (cs : List Condition) : IProp GF := iprop(⌜∀ c ∈ cs, NodeTyped c.Body'⌝)

/-- What a policy owns beside its fields. Its conditions have at most `most` nodes. -/
def policyMemory (weight : Condition → Nat) (most : Nat) (t : GoTree) : IProp GF :=
  iprop(ownScopeEntities t.Action' ∗ ownScopeEntities t.Resource' ∗
    (∃ (dq : DFrac) (anns : List Annotation), (t.Annotations' ↦*{dq} anns : IProp GF)) ∗
    ∃ (dq : DFrac) (cs : List Condition), (t.Conditions' ↦*{dq} cs : IProp GF) ∗ honestNodes cs ∗
      ⌜(cs.map weight).sum ≤ most⌝)

theorem policyMemory_splits (weight : Condition → Nat) (most : Nat) :
    SplitsScopes (GF := GF) (policyMemory weight most) := by
  intro t
  unfold policyMemory
  iintro ⟨Ha, Hr, Hrest⟩
  iframe Ha Hr
  iintro Ha Hr
  iframe

theorem policyMemory_conditions (weight : Condition → Nat) (most : Nat) :
    GivesConditions (GF := GF) (policyMemory weight most) honestNodes weight most := by
  intro t
  unfold policyMemory
  iintro ⟨Ha, Hr, Has, ⟨%dq, %cs, Hcs, Hnodes, %hmost⟩⟩
  iexists t.Conditions', dq, cs
  isplitr
  · ipureintro
    rfl
  isplitr
  · ipureintro
    exact hmost
  iframe Hcs Hnodes
  iintro Hcs Hnodes
  iframe Ha Hr Has
  iexists dq, cs
  iframe
  ipureintro
  exact hmost

end memory

end Perennial.CipherBridge
