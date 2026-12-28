/-
The body of the callback that `principalIdentityNames` gives to `Inspect` (`principalclasses.go:41-71`), quoted from the
translated text, with the three locals that it captures as parameters. `Controls/VisitInNames.lean` finds it in the
translated function once, and neither of the altered copies that are defined beside it.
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

/-- The body. `attr` is the first of the two attributes of the principal that end the walk, and `cleared` what `ok` becomes at
the principal itself: `projects` and false in the Go. -/
def visitBodyOf (attr : GoString) (cleared : Bool) (names fixed ok : Expr) : Expr :=
  (Let "$res0" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Seq (App (Val exceptionDo)
  (Let "node" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "node"))
  (Let "right" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Val #())))
  (Let "left" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad go.bool))) ok)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))))
  (If (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "node"))
  (Let "$a1" (Val #(go!"principal"))
  (App (App (App (Val (GoInstruction (FuncResolve «variable» []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$r0" (Val #cleared)
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair ok (Var "$r0")))))
  (App (Val doExecute)
  (Val #()))))))
  (Let "__p" (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "node"))
  (App (App (Val (GoInstruction (FuncResolve literal [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty]))) (Val #())) (Var "$a0")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "yes" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Let "name" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "yes"))
  (Let "$r0" (Val #true)
  (App (Val doExecute)
  (App (App (App (Val (map.insert _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) names)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "name"))) (Var "$r0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "yes") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "name") (Var "$r0")))))))))))))))
  (If (If (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (App (Val (GoInstruction (GoOp GoEquals _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "left")) (App (Val (GoInstruction (Convert go.untypedNil _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Val UntypedNil))))) (If (If (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "left"))
  (Let "$a1" (Val #(go!"principal"))
  (App (App (App (Val (GoInstruction (FuncResolve «variable» []))) (Val #())) (Var "$a0")) (Var "$a1")))) (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "right"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty] false [go.bool]))))) fixed) (Var "$a0"))) (Val #false)) (Val #true) (If (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "right"))
  (Let "$a1" (Val #(go!"principal"))
  (App (App (App (Val (GoInstruction (FuncResolve «variable» []))) (Val #())) (Var "$a0")) (Var "$a1")))) (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "left"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty] false [go.bool]))))) fixed) (Var "$a0"))) (Val #false))) (Val #false))
  (Let "$r0" (Val #false)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))
  (App (Val doExecute)
  (Val #()))))))
  (Let "$y" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "node"))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty))) (Var "$x"))
  (If (If (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty))) (Var "n")))
  (Let "$a1" (Val #(go!"principal"))
  (Let "$a2" (Val #(attr))
  (App (App (App (App (Val (GoInstruction (FuncResolve «attribute» []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2"))))) (Val #true) (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty))) (Var "n")))
  (Let "$a1" (Val #(go!"principal"))
  (Let "$a2" (Val #(go!"listsPrivate"))
  (App (App (App (App (Val (GoInstruction (FuncResolve «attribute» []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2"))))))
  (Let "$r0" (Val #false)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))
  (App (Val doExecute)
  (Val #()))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeEquals.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeEquals.ty))) (Var "$x"))
  (Let "$r0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Left"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeEquals.ty go!"BinaryNode"))) (Var "n"))))
  (Let "$r1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Right"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeEquals.ty go!"BinaryNode"))) (Var "n"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "right") (Var "$r1"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "left") (Var "$r0"))))))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeNotEquals.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeNotEquals.ty))) (Var "$x"))
  (Let "$r0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Left"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeNotEquals.ty go!"BinaryNode"))) (Var "n"))))
  (Let "$r1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Right"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeNotEquals.ty go!"BinaryNode"))) (Var "n"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "right") (Var "$r1"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "left") (Var "$r0"))))))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIn.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIn.ty))) (Var "$x"))
  (Let "$r0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Left"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIn.ty go!"BinaryNode"))) (Var "n"))))
  (Let "$r1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.BinaryNode.ty go!"Right"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIn.ty go!"BinaryNode"))) (Var "n"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "right") (Var "$r1"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "left") (Var "$r0"))))))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIsIn.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIsIn.ty))) (Var "$x"))
  (Let "$r0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIs.ty go!"Left"))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIsIn.ty go!"NodeTypeIs"))) (Var "n"))))
  (Let "$r1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIsIn.ty go!"Entity"))) (Var "n")))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "right") (Var "$r1"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Pair (Var "left") (Var "$r0"))))))))
  (Let "__p" (App (Val (GoInstruction (TypeAssert2 _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIs.ty))) (Var "$y"))
  (Let "$x" (Fst (Var "__p"))
  (Let "$ok" (Snd (Var "__p"))
  (If (Var "$ok")
  (Let "n" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIs.ty))) (Var "$x"))
  (If (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeIs.ty go!"Left"))) (Var "n")))
  (Let "$a1" (Val #(go!"principal"))
  (App (App (App (Val (GoInstruction (FuncResolve «variable» []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$r0" (Val #false)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))
  (App (Val doExecute)
  (Val #()))))
  (App (Val doExecute)
  (Val #()))))))))))))))))))))))))))))))))
  (App (Val (GoInstruction (GoLoad go.bool))) (Var "$res0"))))

/-- The body as it stands. -/
def visitBody (names fixed ok : Expr) : Expr := visitBodyOf go!"projects" false names fixed ok

/-- Control: another attribute ends the walk. -/
def visitBodyWrongAttribute (names fixed ok : Expr) : Expr := visitBodyOf go!"project" false names fixed ok

/-- Control: the principal itself leaves `ok` true. -/
def visitBodyWrongOk (names fixed ok : Expr) : Expr := visitBodyOf go!"projects" true names fixed ok

end body

end Perennial.CipherBridge
