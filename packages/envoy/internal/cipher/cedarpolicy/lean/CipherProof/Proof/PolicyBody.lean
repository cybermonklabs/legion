/-
The body of the loop of `compile` over a revision's policies, quoted from the translation. The loop is not
proved here. `Controls/PolicyBodyInCompile.lean` fails to build unless this is that term.
-/
module

public import CipherProof.Proof.PolicyRow

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section quote
variable [GooseExts] [GoGlobalContext]

/--
The body of the policy loop (`snapshot.go:77-115`), as it stands in the translated `compile.impl`, over the
locals it captures: the compiled value `c`, the loop's row cell `row`, the revision, the map `limits`, the
closure `rememberGroup`, and `compile`'s three result cells, which only the four early returns write.
`storeField` is the map of `c` that the policy is stored in.
-/
def policyBodyExprOf (storeField : GoString)
    (c row revision limits remember res0 res1 res2 : Expr) : Expr :=
(Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"ID"))) row))
  (Let "id" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "__p" (Let "$a0" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"ID"))) row))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"Text"))) row))
  (App (App (App (Val (GoInstruction (FuncResolve ParsePolicy []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "err" (App (Val (GoInstruction (GoAlloc go.error))) (App (Val (GoInstruction (GoZeroVal go.error))) (Val #())))
  (Let "p" (App (Val (GoInstruction (GoAlloc Policy.ty))) (App (Val (GoInstruction (GoZeroVal Policy.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "__p" (Let "$a0" (App (Val (GoInstruction (GoLoad Policy.ty))) (Var "p"))
  (App (App (Val (GoInstruction (FuncResolve annotations []))) (Val #())) (Var "$a0")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "ann" (App (Val (GoInstruction (GoAlloc bounds.ty))) (App (Val (GoInstruction (GoZeroVal bounds.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)))) (App (Val (GoInstruction (StructFieldRef Policy.ty go!"cedar"))) (Var "p")))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$range" (App (Val (GoInstruction (GoLoad (go.GoType.SliceType github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty)))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Conditions"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"tree"))) (Var "p")) (Val #()))))
  (Let "condition" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty))) (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty))) (Val #())))
  (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty)) (Var "$range"))
  (Lam "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doExecute)
  (Let "$a0" (Let "$a0" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty go!"Body"))) (Var "condition")))
  (App (App (Val (GoInstruction (FuncResolve github_com.cedar_policy.cedar_go.x.exp.ast.NewNode []))) (Val #())) (Var "$a0")))
  (Let "$a1" (Lam "n"
  (Let "$res0" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Seq (App (Val exceptionDo)
  (Let "n" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "n"))
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Val #true)
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "$res0") (Var "$r0"))))))))
  (Let "__p" (Let "$a0" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty))) (Var "n"))
  (App (App (Val (GoInstruction (FuncResolve literal [github_com.cedar_policy.cedar_go.types.EntityUID.ty]))) (Val #())) (Var "$a0")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "ok" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (Let "id" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "ok"))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) remember) (Var "$a0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "ok") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "id") (Var "$r0")))))))))))))))
  (App (Val (GoInstruction (GoLoad go.bool))) (Var "$res0")))))
  (App (App (App (Val (GoInstruction (FuncResolve github_com.cedar_policy.cedar_go.x.exp.ast.Inspect []))) (Val #())) (Var "$a0")) (Var "$a1")))))))
  (App (Val doExecute)
  (Var "$key")))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty))) (Pair (Var "condition") (Var "$value"))))))))))))
  (App (Val doExecute)
  (Let "$a0" (Let "$a0" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.IsPrincipalScopeNode.ty github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsPrincipalScopeNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Principal"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"tree"))) (Var "p")) (Val #())))))
  (App (App (Val (GoInstruction (FuncResolve scopedEntity []))) (Val #())) (Var "$a0")))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) remember) (Var "$a0")))))))
  (Let "$range" (App (Val (GoInstruction (GoLoad (go.GoType.MapType resourceKey.ty github_com.cedar_policy.cedar_go.PolicyMap.ty)))) (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"resourceViews"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)))
  (Let "view" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.PolicyMap.ty))) (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.PolicyMap.ty))) (Val #())))
  (Let "key" (App (Val (GoInstruction (GoAlloc resourceKey.ty))) (App (Val (GoInstruction (GoZeroVal resourceKey.ty))) (Val #())))
  (App (App (Val (map.forRange resourceKey.ty github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Var "$range"))
  (Lam "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)))) (App (Val (GoInstruction (StructFieldRef Policy.ty go!"cedar"))) (Var "p")))
  (App (Val doExecute)
  (App (App (App (Val (map.insert github_com.cedar_policy.cedar_go.PolicyID.ty)) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.PolicyMap.ty))) (Var "view"))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (Var "id"))) (Var "$r0"))))))
  (If (If (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Action"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"tree"))) (Var "p")) (Val #())))))
  (Let "$a1" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (StructFieldRef resourceKey.ty go!"action"))) (Var "key")))
  (App (App (App (Val (GoInstruction (FuncResolve scopeCanMatch []))) (Val #())) (Var "$a0")) (Var "$a1"))))) (Val #true) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Resource"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"tree"))) (Var "p")) (Val #())))))
  (Let "$a1" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (StructFieldRef resourceKey.ty go!"resource"))) (Var "key")))
  (App (App (App (Val (GoInstruction (FuncResolve scopeCanMatch []))) (Val #())) (Var "$a0")) (Var "$a1"))))))
  (App (Val doContinue) (Val #()))
  (App (Val doExecute)
  (Val #()))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore resourceKey.ty))) (Pair (Var "key") (Var "$key")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.PolicyMap.ty))) (Pair (Var "view") (Var "$value"))))))))))))))
  (If (If (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (App (Val (GoInstruction (GoOp GoEquals (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (Pair (App (Val (GoInstruction (GoLoad (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"principalIdentities"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))) (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (Val UntypedNil))))) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (GoLoad Policy.ty))) (Var "p"))
  (Let "$a1" (App (Val (GoInstruction (GoLoad (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"principalIdentities"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)))
  (App (App (App (Val (GoInstruction (FuncResolve principalIdentityNames []))) (Val #())) (Var "$a0")) (Var "$a1"))))) (Val #false))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (Val UntypedNil))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty go.bool)))) (Pair (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"principalIdentities"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)) (Var "$r0")))))
  (App (Val doExecute)
  (Val #()))))))
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool))) (App (Val (GoInstruction (GoOp GoEquals github_com.cedar_policy.cedar_go.x.exp.ast.Effect.ty))) (Pair (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.Effect.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Effect"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"tree"))) (Var "p")) (Val #())))) (Val #true))))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) limits)
  (Let "$a1" (App (Val (GoInstruction (GoLoad Policy.ty))) (Var "p"))
  (Let "$a2" (App (Val (GoInstruction (GoLoad bounds.ty))) (Var "ann"))
  (App (App (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Compiled.ty) go!"addBounds"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)) (Var "$a0")) (Var "$a1")) (Var "$a2"))))))
  (App (Val doExecute)
  (Val #()))))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert github_com.cedar_policy.cedar_go.PolicyID.ty)) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.PolicyMap.ty))) (App (Val (GoInstruction (StructFieldRef Compiled.ty storeField))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (Var "id"))) (Var "$r0")))))))
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool))) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (App (Val (GoInstruction (GoOp GoEquals go.error))) (Pair (App (Val (GoInstruction (GoLoad go.error))) (Var "err")) (App (Val (GoInstruction (Convert go.untypedNil go.error))) (Val UntypedNil))))))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty)))) (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: %w"))
  (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any))) (App (Val (GoInstruction (GoLoad go.int64))) revision))
  (Let "$sl1" (App (Val (GoInstruction (Convert go.error go.any))) (App (Val (GoInstruction (GoLoad go.error))) (Var "err")))
  (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any)))) (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))), (KeyedElement none (ElementExpression go.any (Var "$sl1")))]))))
  (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty)))) (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute)
  (Val #()))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair (Var "err") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore bounds.ty))) (Pair (Var "ann") (Var "$r0")))))))))))))
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool))) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (App (Val (GoInstruction (GoOp GoEquals go.string))) (Pair (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"Effect"))) (Var "p")) (Val #())) (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"Effect"))) row))))))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty)))) (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"policy %q: row effect %q disagrees with %s"))
  (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.string go.any))) (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"ID"))) row)))
  (Let "$sl1" (App (Val (GoInstruction (Convert go.string go.any))) (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"Effect"))) row)))
  (Let "$sl2" (App (Val (GoInstruction (Convert go.string go.any))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType Policy.ty) go!"Effect"))) (Var "p")) (Val #())))
  (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any)))) (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))), (KeyedElement none (ElementExpression go.any (Var "$sl1"))), (KeyedElement none (ElementExpression go.any (Var "$sl2")))])))))
  (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty)))) (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute)
  (Val #()))))))
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool))) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (App (Val (GoInstruction (GoOp GoEquals go.error))) (Pair (App (Val (GoInstruction (GoLoad go.error))) (Var "err")) (App (Val (GoInstruction (Convert go.untypedNil go.error))) (Val UntypedNil))))))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty)))) (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: %w"))
  (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any))) (App (Val (GoInstruction (GoLoad go.int64))) revision))
  (Let "$sl1" (App (Val (GoInstruction (Convert go.error go.any))) (App (Val (GoInstruction (GoLoad go.error))) (Var "err")))
  (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any)))) (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))), (KeyedElement none (ElementExpression go.any (Var "$sl1")))]))))
  (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty)))) (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute)
  (Val #()))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair (Var "err") (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore Policy.ty))) (Pair (Var "p") (Var "$r0"))))))))))))))
  (Let "__p" (App (App (Val (map.lookup2 github_com.cedar_policy.cedar_go.PolicyID.ty (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.PolicyMap.ty))) (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"policies"))) (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c)))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (Var "id")))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "exists" (App (Val (GoInstruction (GoAlloc go.bool))) (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "exists"))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty)))) (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: duplicate policy ID %q"))
  (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any))) (App (Val (GoInstruction (GoLoad go.int64))) revision))
  (Let "$sl1" (App (Val (GoInstruction (Convert go.string go.any))) (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty go!"ID"))) row)))
  (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any)))) (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))), (KeyedElement none (ElementExpression go.any (Var "$sl1")))]))))
  (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.MapType github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty)))) (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "exists") (Var "$r1")))))))
  (App (Val doExecute)
  (Var "$r0"))))))))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.types.PolicyID.ty))) (Pair (Var "id") (Var "$r0")))))))))
  (App (Val doExecute)
  (Var "$key")))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty))) (Pair row (Var "$value"))))))

/-- The body as it stands in `compile`. -/
def policyBodyExpr (c row revision limits remember res0 res1 res2 : Expr) : Expr :=
  policyBodyExprOf go!"policies" c row revision limits remember res0 res1 res2

/-- Control: the policy stored among the views. -/
def policyBodyWrongMap (c row revision limits remember res0 res1 res2 : Expr) : Expr :=
  policyBodyExprOf go!"resourceViews" c row revision limits remember res0 res1 res2

/-- The closure `slice.forRange` is given, once the locals have addresses. -/
def policyBody (c_ptr row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 : Loc) : GoFunc :=
  func.mk BAnon "$key" (policyBodyExpr (Val #c_ptr) (Val #row_ptr) (Val #revision_ptr) (Val #limits_ptr)
    (Val #remember_ptr) (Val #res0) (Val #res1) (Val #res2))

end quote

end Perennial.CipherBridge
