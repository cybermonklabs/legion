/-
The body of the closure `fixed` of `principalIdentityNames` (`principalclasses.go:24-38`), quoted from the translated text, with
the two locals that it captures as parameters. `Controls/FixedInNames.lean` finds it in the translated function once, and
neither of the altered copies that are defined beside it.
-/
module

public import CipherProof.Proof.PolicyRowEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section body
variable [GooseExts] [GoGlobalContext]

/-- The body. `other` is what it answers for a node that is neither an entity nor a set, and `element` for a set with an
element that it answers false for: both are false in the Go. -/
def fixedBodyOf (other element : Bool) (names fixed : Expr) : Expr :=
  (Let "$res0" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Seq (App (Val exceptionDo)
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "n"))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Val #other)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "n")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "ok" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Let "set" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "ok"))
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Val #true)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))))
  (Let "$range" (App (Val (GoInstruction (GoLoad (go.GoType.SliceType _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty)))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty go!"Elements"))) (Var "set")))
  (Let "element" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Val #())))
  (App (App (Val (slice.forRange _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty)) (Var "$range"))
  (Lam "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "element"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty] false [go.bool]))))) fixed) (Var "$a0"))))
  (Let "$r0" (Val #element)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (Var "$key")))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "element") (Var "$value")))))))))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "ok") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty))) (Pair (Var "set") (Var "$r0")))))))))))))))
  (Let "__p" (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "n"))
  (App (App (Val (GoInstruction (FuncResolve literal [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty]))) (Val #())) (Var "$a0")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "ok" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Let "name" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "ok"))
  (Let "$r0" (Val #true)
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Val #true)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) names)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "name"))) (Var "$r0")))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "ok") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "name") (Var "$r0")))))))))))))))
  (App (Val (GoInstruction (GoLoad go.bool))) (Var "$res0"))))

/-- The body as it stands. -/
def fixedBody (names fixed : Expr) : Expr := fixedBodyOf false false names fixed

/-- Control: any other node counts as fixed. -/
def fixedBodyWrongOther (names fixed : Expr) : Expr := fixedBodyOf true false names fixed

/-- Control: a set counts as fixed when an element does not. -/
def fixedBodyWrongElement (names fixed : Expr) : Expr := fixedBodyOf false true names fixed

end body

end Perennial.CipherBridge
