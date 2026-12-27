/-
The body of the loop of `compile` over a revision's profiles, quoted from the translation. The loop
is not proved here. `Controls/ProfileBodyInCompile.lean` fails to build unless this is that term.
-/
module

public import CipherProof.Proof.CredentialLoop

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev
open github_com.cedar_policy.cedar_go

section quote
variable [GooseExts] [GoGlobalContext]

/--
The body of the profile loop (`snapshot.go:54-69`), as it stands in the translated
`compile.impl`, over the locals it captures: the compiled value `c`, the loop's row cell `row`,
the revision, and `compile`'s three result cells, which only the two early returns write.

`action` is allocated inside the body, so it is not a parameter.
-/
def profileBodyExprOf (ety insertField : GoString)
    (c row revision res0 res1 res2 : Expr) : Expr :=
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad ProfileRow.ty))) row)
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool)))
        (App (Val (GoInstruction (GoOp GoEquals go.string)))
        (Pair (App (Val (GoInstruction (StructFieldGet CredentialAttributes.ty go!"Kind")))
                (App (Val (GoInstruction (StructFieldGet CredentialRow.ty go!"Attributes")))
                (App (App (Val (map.lookup1 go.string CredentialRow.ty))
                    (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string CredentialRow.ty))))
                    (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"credentials")))
                    (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
                  (App (Val (GoInstruction (GoLoad go.string)))
                    (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Credential"))) row)))))
              (Val #(go!"github-app")))))
  (Let "$r0" (Val #(go!"use"))
  (Let "action" (App (Val (GoInstruction (GoAlloc
      github_com.sjawhar.envoy.«internal».cipher.policy.Action.ty)))
    (App (Val (GoInstruction (GoZeroVal
      github_com.sjawhar.envoy.«internal».cipher.policy.Action.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (App (Val (GoInstruction (FuncResolve go.make1 [PolicyMap.ty]))) (Val #()))
    (Val #()))
  (App (Val doExecute)
  (App (App (App (Val (map.insert resourceKey.ty))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType resourceKey.ty PolicyMap.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"resourceViews")))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (Let "$v0" (Let "$a0" (Val #(go!"Action"))
      (Let "$a1" (App (Val (GoInstruction (GoLoad
          github_com.sjawhar.envoy.«internal».cipher.policy.Action.ty))) (Var "action"))
      (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0"))
        (Var "$a1"))))
    (Let "$v1" (Let "$a0" (Val #ety)
      (Let "$a1" (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row))
      (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0"))
        (Var "$a1"))))
    (App (Val (GoInstruction (CompositeLiteral resourceKey.ty)))
      (LiteralValue [(KeyedElement none (ElementExpression types.EntityUID.ty (Var "$v0"))),
        (KeyedElement none (ElementExpression types.EntityUID.ty (Var "$v1")))])))))
    (Var "$r0"))))))
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool)))
        (App (Val (GoInstruction (GoUnOp GoNot go.bool)))
        (App (Val (GoInstruction (GoOp GoEquals go.string)))
        (Pair (App (Val (GoInstruction (GoLoad go.string)))
                (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"BindingAppID"))) row))
              (Val #(go!""))))))
  (Let "$r0" (Val #(go!"app-operation"))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore
      github_com.sjawhar.envoy.«internal».cipher.policy.Action.ty)))
    (Pair (Var "action") (Var "$r0")))))
  (App (Val doExecute) (Val #()))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore
      github_com.sjawhar.envoy.«internal».cipher.policy.Action.ty)))
    (Pair (Var "action") (Var "$r0")))))))
  (App (Val doExecute) (Val #())))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert go.string))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string ProfileRow.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty insertField)))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (App (Val (GoInstruction (GoLoad go.string)))
      (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row)))
    (Var "$r0")))))))
  (Let "__p" (App (App (Val (map.lookup2 go.string CredentialRow.ty))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string CredentialRow.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"credentials")))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (App (Val (GoInstruction (GoLoad go.string)))
      (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Credential"))) row)))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "exists" (App (Val (GoInstruction (GoAlloc go.bool)))
    (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (GoUnOp GoNot go.bool)))
        (App (Val (GoInstruction (GoLoad go.bool))) (Var "exists")))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty))))
    (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil
      (go.GoType.MapType types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: profile %q has no credential %q"))
    (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any)))
        (App (Val (GoInstruction (GoLoad go.int64))) revision))
      (Let "$sl1" (App (Val (GoInstruction (Convert go.string go.any)))
        (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row)))
      (Let "$sl2" (App (Val (GoInstruction (Convert go.string go.any)))
        (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Credential"))) row)))
      (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any))))
        (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))),
          (KeyedElement none (ElementExpression go.any (Var "$sl1"))),
          (KeyedElement none (ElementExpression go.any (Var "$sl2")))])))))
    (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0"))
      (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn) (Val #()))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore (go.GoType.MapType types.EntityUID.ty bounds.ty))))
      (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty))))
      (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute) (Val #())))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "exists") (Var "$r1")))))))
  (App (Val doExecute) (Var "$r0"))))))))))))
  (Let "__p" (App (App (Val (map.lookup2 go.string ProfileRow.ty))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string ProfileRow.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"profiles")))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (App (Val (GoInstruction (GoLoad go.string)))
      (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row)))
  (Let "$ret0" (Fst (Var "__p"))
  (Let "$ret1" (Snd (Var "__p"))
  (Let "$r0" (Var "$ret0")
  (Let "$r1" (Var "$ret1")
  (Let "exists" (App (Val (GoInstruction (GoAlloc go.bool)))
    (App (Val (GoInstruction (GoZeroVal go.bool))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (If (App (Val (GoInstruction (GoLoad go.bool))) (Var "exists")) (Val #true)
        (App (Val (GoInstruction (GoOp GoEquals go.string)))
        (Pair (App (Val (GoInstruction (GoLoad go.string)))
                (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row))
              (Val #(go!"")))))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty))))
    (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil
      (go.GoType.MapType types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: invalid or duplicate profile name %q"))
    (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any)))
        (App (Val (GoInstruction (GoLoad go.int64))) revision))
      (Let "$sl1" (App (Val (GoInstruction (Convert go.string go.any)))
        (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef ProfileRow.ty go!"Name"))) row)))
      (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.any))))
        (LiteralValue [(KeyedElement none (ElementExpression go.any (Var "$sl0"))),
          (KeyedElement none (ElementExpression go.any (Var "$sl1")))]))))
    (App (App (App (Val (GoInstruction (FuncResolve fmt.Errorf []))) (Val #())) (Var "$a0"))
      (Var "$a1"))))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn) (Val #()))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore go.error))) (Pair res2 (Var "$r2")))))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore (go.GoType.MapType types.EntityUID.ty bounds.ty))))
      (Pair res1 (Var "$r1")))))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore (go.GoType.PointerType Compiled.ty))))
      (Pair res0 (Var "$r0"))))))))
  (App (Val doExecute) (Val #())))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore go.bool))) (Pair (Var "exists") (Var "$r1")))))))
  (App (Val doExecute) (Var "$r0"))))))))))))
  (App (Val doExecute) (Var "$key")))))
  (App (Val doExecute)
    (App (Val (GoInstruction (GoStore ProfileRow.ty))) (Pair row (Var "$value"))))))

/-- The body as it stands in `compile`: the profile entity type, and the insert into
`profiles`. -/
def profileBodyExpr (c row revision res0 res1 res2 : Expr) : Expr :=
  profileBodyExprOf go!"Profile" go!"profiles" c row revision res0 res1 res2

/-- Control: the view keyed by a `Credential` entity. -/
def profileBodyWrongType (c row revision res0 res1 res2 : Expr) : Expr :=
  profileBodyExprOf go!"Credential" go!"profiles" c row revision res0 res1 res2

/-- Control: the row stored in the credentials map. -/
def profileBodyWrongMap (c row revision res0 res1 res2 : Expr) : Expr :=
  profileBodyExprOf go!"Profile" go!"credentials" c row revision res0 res1 res2

/-- The closure `slice.forRange` is given, once the locals have addresses. -/
def profileBody (c_ptr row_ptr revision_ptr res0 res1 res2 : Loc) : GoFunc :=
  func.mk BAnon "$key" (profileBodyExpr (Val #c_ptr) (Val #row_ptr) (Val #revision_ptr)
    (Val #res0) (Val #res1) (Val #res2))

end quote

end Perennial.CipherBridge
