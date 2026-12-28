/-
The premises of `wp_compile_retains` that a function in the place of the Go's can meet, met together, with one memory of a
policy (`policyMemory`) and one policy that has something in each part of it: an `in [...]` scope with an entity, an
annotation, and a condition whose node is an entity.

**The functions here are stand-ins, and not the Go.** They show that the premises do not contradict one another, and
nothing about `ParsePolicy`, `annotations`, `principalIdentityNames`, `groupAddress`, `NewNode` or `Inspect`. One premise
names the Go's function itself, so no stand-in can meet it, and it is not in `premises_together`: `AddBoundsAnswers`.
`Proof/AddBounds.lean` has it for every memory that meets `SplitsScopes`, and the first part here is that this one does.

The walk lends `ownVisited` for each node, which is what `names_answers` asks of `Inspect`. That is enough for these stand-ins and
not for the Go: `annotations` and `Inspect` read more of the memory inside a condition's nodes, such as the arguments of a
call. `wp_compile_retains` is for every `own`, so the proofs of those functions can choose a larger one.
-/
module

public import CipherProof.Proof.PolicyMemory
public import CipherProof.Proof.CompileRetains
public import CipherProof.Proof.Visit

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section together
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

/-! ## The policy -/

def oneEntity : GoEntityUID := ⟨go!"Action", go!"use"⟩
def oneAnnotation : Annotation := ⟨go!"maxGrant", go!"60s"⟩

/-- A node that is the entity: `literal` gives it, and `rememberGroup` gets it. -/
def oneNode : GoInterface :=
  interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty
    #(github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.mk
      (interface.mkOk github_com.cedar_policy.cedar_go.types.EntityUID.ty #oneEntity))

def oneCondition : Condition := ⟨true, oneNode⟩

/-- The scope `in [...]` over the array of `es`. -/
def inScope (es : GoSlice) : GoInterface :=
  interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
    #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.mk es)

def oneTree (es anns cs : GoSlice) : GoTree :=
  { (zero_val GoTree) with Annotations' := anns, Principal' := allScope, Action' := inScope es, Resource' := allScope,
                           Conditions' := cs }

include hG sem types_sem ast_sem in
/-- The array of an `in [...]` scope is the one that the scope's value holds. -/
theorem scopeTypeInSet_inj {a b : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet} (heq : (#a : val) = #b) :
    a.Entities' = b.Entities' := by
  have getField {f : GoString} (v : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet) (w : GoSlice)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.underlying f) #v
        (Val #w)) := h.isGoStep_det_internal.isGoStep_pure_det
  have ha := getField a a.Entities' (github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.TypeAssumptions.get_Entities a)
  have hb := getField b b.Entities' (github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.TypeAssumptions.get_Entities b)
  rw [heq, hb] at ha
  have h : Val #(a.Entities') = Val #(b.Entities') := (congrFun ha (Val #(b.Entities'))).mp rfl
  exact go.intoVal_inj (Expr.Val.inj h)

/-- `inScope` is of no other scope type. -/
theorem inScope_other {t : go.GoType} (es : GoSlice)
    (h : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠ t) (v : val) : inScope es ≠ interface.mkOk t v :=
  fun e => h (congrArg (fun g : GoInterface => match g with | .ok i => i.ty | .nil => go.string) e)

theorem oneTree_typed (es anns cs : GoSlice) : TreeTyped (oneTree es anns cs) := by
  have hall : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty
    intro h; injection h with h; simp at h
  have hin : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
    intro h; injection h with h; simp at h
  have his : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty
    intro h; injection h with h; simp at h
  have hisin : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
    intro h; injection h with h; simp at h
  exact ⟨⟨fun v h => absurd h (inScope_other es hall v), fun v h => absurd h (inScope_other es inSet_ne_eq v),
      fun v h => absurd h (inScope_other es hin v), fun v h => by cases h; exact ⟨_, rfl⟩,
      fun v h => absurd h (inScope_other es his v), fun v h => absurd h (inScope_other es hisin v)⟩,
    allTree_typed.2.1, allTree_typed.2.2⟩

theorem oneNode_typed : NodeTyped oneNode := by
  intro v h
  cases h
  refine ⟨_, rfl, fun w hw => ?_⟩
  cases hw
  exact ⟨_, rfl⟩

set_option hygiene false in
/-- The type of an entity node is not `t`. -/
local macro "not_a " t:ident : tactic => `(tactic| (
  unfold github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty $t
  intro h
  injection h with h
  simp at h))

theorem oneNode_other {t : go.GoType} (h : github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty ≠ t) (v : val) :
    oneNode ≠ interface.mkOk t v := fun e => h (mkOk_ty e)

/-- What `Inspect` lends for that node: it is no comparison, so it holds no array. -/
theorem oneNode_visited : ⊢ ownVisited (GF := GF) oneNode := by
  have typed : NodeTyped oneNode ∧ VariableTyped oneNode ∧ AccessTyped oneNode :=
    ⟨oneNode_typed, fun v h => absurd h (oneNode_other (t := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.ty) (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.ty) v),
      fun v h => absurd h (oneNode_other (t := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty) (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty) v)⟩
  have none' : Visited oneNode none := by
    refine .other fun t ht v => ?_
    simp only [List.mem_cons, List.not_mem_nil, or_false] at ht
    rcases ht with rfl | rfl | rfl | rfl | rfl | rfl
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeEquals.ty) v
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeNotEquals.ty) v
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIn.ty) v
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIsIn.ty) v
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty) v
    · exact oneNode_other (by not_a github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIs.ty) v
  ihave Hl := noNode_own (GF := GF)
  ihave Hr := noNode_own (GF := GF)
  iapply (visited_none (GF := GF) (l := noNode) (r := noNode) typed none') $$ [Hl Hr]
  -- both facts are persistent, and `iframe` leaves those; `Visit.lean` ends the same goal so
  isplitr
  · iexact Hl
  iexact Hr

theorem visited_typed (n : GoInterface) : ownVisited (GF := GF) n ⊢ ⌜NodeTyped n⌝ := by
  unfold ownVisited
  iintro ⟨%h, -⟩
  ipureintro
  exact h.1

/-- What the conditions' nodes own: for each condition, what the callback of `principalIdentityNames` reads at its node. -/
def visitedNodes : List Condition → IProp GF
  | [] => iprop(True)
  | c :: cs => iprop(ownVisited c.Body' ∗ visitedNodes cs)

theorem visitedNodes_borrow {c : Condition} : ∀ {cs : List Condition}, c ∈ cs →
    visitedNodes (GF := GF) cs ⊢ ownVisited c.Body' ∗ (ownVisited c.Body' -∗ visitedNodes cs)
  | d :: cs, h => by
    unfold visitedNodes
    rcases List.mem_cons.mp h with h | h
    · subst h
      iintro ⟨Hn, Hcs⟩
      iframe Hn
      iintro Hn
      iframe
    · have ih := visitedNodes_borrow h
      iintro ⟨Hd, Hcs⟩
      icases ih $$ Hcs with ⟨Hn, Hback⟩
      iframe Hn
      iintro Hn
      iframe Hd
      iapply Hback
      iexact Hn

/-- The memory for the stand-ins: a condition has one node, and a policy one condition at most. -/
def oneMemory : GoTree → IProp GF := policyMemory visitedNodes (fun _ => 1) 1

/-- The three arrays are the policy's memory. -/
theorem oneTree_memory (es anns cs : GoSlice) :
    ((es ↦* [oneEntity] : IProp GF) ∗ (anns ↦* [oneAnnotation] : IProp GF) ∗ (cs ↦* [oneCondition] : IProp GF)) ⊢
      oneMemory (oneTree es anns cs) := by
  iintro ⟨Hes, Hanns, Hcs⟩
  unfold oneMemory policyMemory
  dsimp only [oneTree]
  isplitl [Hes]
  · unfold ownScopeEntities
    iexists es, (DFrac.own 1), [oneEntity]
    iframe
    ipureintro
    intro x hx
    have hv : (#(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.mk es) : val) = #x :=
      congrArg (fun g : GoInterface => match g with | .ok i => i.v | .nil => #()) hx
    exact (scopeTypeInSet_inj (hlc := hlc) (GF := GF) hv).symm
  isplitr
  · unfold ownScopeEntities
    iexists slice.nil, (DFrac.own 1), []
    isplitr
    · iapply ownSlice_nil
    ipureintro
    intro x hx
    have hne : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
        github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty := by
      unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
      intro h; injection h with h; simp at h
    exact absurd hx (allScope_other hne _)
  isplitl [Hanns]
  · iexists (DFrac.own 1), [oneAnnotation]
    iexact Hanns
  iexists (DFrac.own 1), [oneCondition]
  isplitl [Hcs]
  · iexact Hcs
  isplitr
  · simp only [visitedNodes, oneCondition]
    isplitl []
    · iapply oneNode_visited
    itrivial
  ipureintro
  simp

/-! ## The stand-ins -/

/-- In the place of `ParsePolicy`: it makes the three arrays and the policy, whatever the text is. -/
def parseOne : val :=
  LamV "id" (Lam "text"
    (Let "es" (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType github_com.cedar_policy.cedar_go.types.EntityUID.ty))))
        (LiteralValue [KeyedElement none (ElementExpression github_com.cedar_policy.cedar_go.types.EntityUID.ty (Val #oneEntity))]))
    (Let "anns" (App (Val (GoInstruction (CompositeLiteral
          (go.GoType.SliceType github_com.cedar_policy.cedar_go.x.exp.ast.AnnotationType.ty))))
        (LiteralValue [KeyedElement none (ElementExpression github_com.cedar_policy.cedar_go.x.exp.ast.AnnotationType.ty
          (Val #oneAnnotation))]))
    (Let "cs" (App (Val (GoInstruction (CompositeLiteral
          (go.GoType.SliceType github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty))))
        (LiteralValue [KeyedElement none (ElementExpression github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty
          (Val #oneCondition))]))
    (Let "scope" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
          github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty)))
        (App (Val (GoInstruction (CompositeLiteral github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty)))
          (LiteralValue [KeyedElement (some (KeyField go!"Entities"))
            (ElementExpression (go.GoType.SliceType github_com.cedar_policy.cedar_go.types.EntityUID.ty) (Var "es"))])))
    (Let "t" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty)))
        (Val #(oneTree slice.nil slice.nil slice.nil)))
    (Seq (App (Val (GoInstruction (GoStore (go.GoType.SliceType github_com.cedar_policy.cedar_go.x.exp.ast.AnnotationType.ty))))
        (Pair (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Annotations"))) (Var "t"))
          (Var "anns")))
    (Seq (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty)))
        (Pair (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Action"))) (Var "t"))
          (Var "scope")))
    (Seq (App (Val (GoInstruction (GoStore (go.GoType.SliceType github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty))))
        (Pair (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Conditions"))) (Var "t"))
          (Var "cs")))
    (Let "c" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.Policy.ty)))
        (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.Policy.ty))) (Val #())))
    (Seq (App (Val (GoInstruction (GoStore (go.GoType.PointerType github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty))))
        (Pair (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.Policy.ty go!"ast"))) (Var "c"))
          (Var "t")))
    (Pair (App (Val (GoInstruction (CompositeLiteral Policy.ty)))
        (LiteralValue [(KeyedElement (some (KeyField go!"id")) (ElementExpression go.string (Var "id"))),
          (KeyedElement (some (KeyField go!"cedar"))
            (ElementExpression (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty) (Var "c")))]))
      (Val #interface.nil)))))))))))))

/-- In the place of `annotations`: no bound, and no error. -/
def annotationsNone : val := LamV "p" (Val (PairV #(zero_val bounds) #interface.nil))

/-- In the place of `principalIdentityNames`: the set of names stays as it is. -/
def namesSame : val := LamV "p" (Lam "m" (Val #true))

/-- In the place of `groupAddress`: the id. -/
def addressSame : val := LamV "s" (Var "s")

/-- In the place of `xast.NewNode`. -/
def nodeOf : val :=
  LamV "n" (App (Val (GoInstruction (CompositeLiteral github_com.cedar_policy.cedar_go.x.exp.ast.Node.ty)))
    (LiteralValue [KeyedElement (some (KeyField go!"v")) (ElementExpression github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty (Var "n"))]))

/-- In the place of `xast.Inspect`: it calls `fn` once, on the node that it is given. -/
def inspectOnce : val :=
  LamV "n" (Lam "fn"
    (Seq (App (Var "fn") (App (Val (GoInstruction (StructFieldGet
        github_com.cedar_policy.cedar_go.x.exp.ast.Node.underlying go!"v"))) (Var "n")))
      (Val #())))

theorem annotationsNone_answers : AnnotationsAnswers (GF := GF) annotationsNone oneMemory := by
  intro pv t
  iintro %Φ ⟨-, Hp⟩ HΦ
  unfold annotationsNone
  wp_call
  iapply HΦ
  iframe
  ileft
  ipureintro
  rfl

theorem namesSame_answers : NamesAnswers (GF := GF) namesSame oneMemory := by
  intro pv t m ids _
  iintro %Φ ⟨-, Hp, Hm⟩ HΦ
  unfold namesSame
  wp_call
  iapply HΦ
  iframe

theorem addressSame_answers : AddressesGroups (GF := GF) addressSame := by
  intro s
  iintro %Φ - HΦ
  unfold addressSame
  wp_call
  iapply HΦ
  itrivial

theorem nodeOf_makes : MakesNode (GF := GF) nodeOf := by
  intro g
  iintro %Φ - HΦ
  unfold nodeOf
  wp_call
  try wp_auto
  iapply HΦ
  ipureintro
  rfl

theorem inspectOnce_walks : WalksNodes (GF := GF) inspectOnce visitedNodes (fun _ => 1) ownVisited := by
  intro cs c hc nd hnd fn I _ hfn n
  iintro %Φ ⟨HI, Hnodes⟩ HΦ
  icases (visitedNodes_borrow hc) $$ Hnodes with ⟨Hn, Hback⟩
  rw [← hnd]
  ihave %hn := (visited_typed nd.v') $$ Hn
  unfold inspectOnce
  wp_call
  try wp_pures
  wp_apply (hfn n nd.v' hn) $$ [HI Hn] as %b ⟨HI, Hn⟩
  · iframe
  try wp_pures
  iapply HΦ
  iframe HI
  iapply Hback
  iexact Hn

theorem parseOne_parses :
    ParsesAs (GF := GF) parseOne oneMemory (fun _ scopes => ∃ es, scopes = (inScope es, allScope))
      (fun _ => True) := by
  intro id text _
  iintro %Φ - HΦ
  unfold parseOne
  wp_call
  try wp_auto
  wp_apply wp_slice_literal (V := GoEntityUID) [oneEntity]
  isplitr
  · ipureintro
    rfl
  iintro %l₁ ⟨Hes, -⟩
  generalize slice.mk l₁ _ _ = es
  try wp_auto
  wp_apply wp_slice_literal (V := Annotation) [oneAnnotation]
  isplitr
  · ipureintro
    rfl
  iintro %l₂ ⟨Hanns, -⟩
  generalize slice.mk l₂ _ _ = anns
  try wp_auto
  wp_apply wp_slice_literal (V := Condition) [oneCondition]
  isplitr
  · ipureintro
    rfl
  iintro %l₃ ⟨Hcs, -⟩
  generalize slice.mk l₃ _ _ = cs
  try wp_auto
  ihave Ht : t_ptr ↦ oneTree es anns cs $$ [t]
  · dsimp only [oneTree, inScope]
    iexact t
  iapply HΦ
  unfold parsedOwns
  ileft
  isplitr
  · ipureintro
    exact ⟨rfl, rfl⟩
  iexists oneTree es anns cs
  isplitr
  · ipureintro
    exact ⟨⟨es, rfl⟩, oneTree_typed es anns cs⟩
  ihave Hmem := oneTree_memory es anns cs $$ [Hes Hanns Hcs]
  · iframe
  iStructNamed Ht
  iStructNamed c
  iStructNamed Position
  unfold ownPolicy
  iexists t_ptr
  iframe

/-- All of them at once, with one memory: the two conditions on `own`, for every policy, and the premises about six
functions, for the stand-ins above. -/
theorem premises_together :
    SplitsScopes (GF := GF) oneMemory ∧ GivesConditions (GF := GF) oneMemory visitedNodes (fun _ => 1) 1 ∧
      ParsesAs (GF := GF) parseOne oneMemory (fun _ scopes => ∃ es, scopes = (inScope es, allScope))
        (fun _ => True) ∧
      AnnotationsAnswers (GF := GF) annotationsNone oneMemory ∧ NamesAnswers (GF := GF) namesSame oneMemory ∧
      AddressesGroups (GF := GF) addressSame ∧ MakesNode (GF := GF) nodeOf ∧
      WalksNodes (GF := GF) inspectOnce visitedNodes (fun _ => 1) ownVisited :=
  ⟨policyMemory_splits _ _ _, policyMemory_conditions _ _ _, parseOne_parses, annotationsNone_answers, namesSame_answers,
    addressSame_answers, nodeOf_makes, inspectOnce_walks⟩

end together

end Perennial.CipherBridge
