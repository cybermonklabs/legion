/-
The body of the loop of `compile` over a revision's credentials, quoted from the translation. The
loop is not proved here.
-/

module

public import CipherProof.Proof.Keys

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev
open github_com.cedar_policy.cedar_go

section quote
variable [GooseExts] [GoGlobalContext]

/--
The body of the credential loop (`snapshot.go:45-53`), as it stands in the translated
`compile.impl`, over the locals it captures: the compiled value `c`, the loop's row cell `row`,
the revision `revision`, and `compile`'s own three result cells, which only the early return
writes.

`Controls/CredentialBodyInCompile.lean` fails to build unless this is that term.
-/
def credentialBodyExprOf (ety insertField : GoString)
    (c row revision res0 res1 res2 : Expr) : Expr :=
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad CredentialRow.ty))) row)
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (App (Val (GoInstruction (Convert go.untypedBool go.bool)))
        (App (Val (GoInstruction (GoOp GoEquals go.string)))
        (Pair (App (Val (GoInstruction (GoLoad go.string)))
                (App (Val (GoInstruction (StructFieldRef CredentialAttributes.ty go!"Kind")))
                (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Attributes"))) row)))
              (Val #(go!"github-app")))))
  (Let "$r0" (App (App (Val (GoInstruction (FuncResolve go.make1 [PolicyMap.ty]))) (Val #()))
    (Val #()))
  (App (Val doExecute)
  (App (App (App (Val (map.insert resourceKey.ty))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType resourceKey.ty PolicyMap.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"resourceViews")))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (Let "$v0" (Let "$a0" (Val #(go!"Action"))
      (Let "$a1" (Val #(go!"use"))
      (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0"))
        (Var "$a1"))))
    (Let "$v1" (Let "$a0" (Val #ety)
      (Let "$a1" (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Name"))) row))
      (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0"))
        (Var "$a1"))))
    (App (Val (GoInstruction (CompositeLiteral resourceKey.ty)))
      (LiteralValue [(KeyedElement none (ElementExpression types.EntityUID.ty (Var "$v0"))),
        (KeyedElement none (ElementExpression types.EntityUID.ty (Var "$v1")))])))))
    (Var "$r0"))))
  (App (Val doExecute) (Val #())))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert go.string))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string CredentialRow.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty insertField)))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (App (Val (GoInstruction (GoLoad go.string)))
      (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Name"))) row)))
    (Var "$r0")))))))
  (Let "__p" (App (App (Val (map.lookup2 go.string CredentialRow.ty))
      (App (Val (GoInstruction (GoLoad (go.GoType.MapType go.string CredentialRow.ty))))
      (App (Val (GoInstruction (StructFieldRef Compiled.ty go!"credentials")))
      (App (Val (GoInstruction (GoLoad (go.GoType.PointerType Compiled.ty)))) c))))
    (App (Val (GoInstruction (GoLoad go.string)))
      (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Name"))) row)))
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
                (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Name"))) row))
              (Val #(go!"")))))
  (Let "$r0" (App (Val (GoInstruction (Convert go.untypedNil (go.GoType.PointerType Compiled.ty))))
    (Val UntypedNil))
  (Let "$r1" (App (Val (GoInstruction (Convert go.untypedNil
      (go.GoType.MapType types.EntityUID.ty bounds.ty)))) (Val UntypedNil))
  (Let "$r2" (Let "$a0" (Val #(go!"revision %d: invalid or duplicate credential name %q"))
    (Let "$a1" (Let "$sl0" (App (Val (GoInstruction (Convert go.int64 go.any)))
        (App (Val (GoInstruction (GoLoad go.int64))) revision))
      (Let "$sl1" (App (Val (GoInstruction (Convert go.string go.any)))
        (App (Val (GoInstruction (GoLoad go.string)))
        (App (Val (GoInstruction (StructFieldRef CredentialRow.ty go!"Name"))) row)))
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
    (App (Val (GoInstruction (GoStore CredentialRow.ty))) (Pair row (Var "$value"))))))


/-- The body as it stands in `compile`: the credential entity type, and the insert into
`credentials`. -/
def credentialBodyExpr (c row revision res0 res1 res2 : Expr) : Expr :=
  credentialBodyExprOf go!"Credential" go!"credentials" c row revision res0 res1 res2

/-- Control: the view keyed by a `Profile` entity. -/
def credentialBodyWrongType (c row revision res0 res1 res2 : Expr) : Expr :=
  credentialBodyExprOf go!"Profile" go!"credentials" c row revision res0 res1 res2

/-- Control: the row stored in the profiles map. -/
def credentialBodyWrongMap (c row revision res0 res1 res2 : Expr) : Expr :=
  credentialBodyExprOf go!"Credential" go!"profiles" c row revision res0 res1 res2

/-- The loop as it must stand in `compile`. -/
def credentialLoop : Expr :=
  App (App (Val (slice.forRange CredentialRow.ty)) (Var "$range"))
    (Lam "$key" (credentialBodyExpr (Var "c") (Var "row") (Var "revision")
      (Var "$res0") (Var "$res1") (Var "$res2")))

def credentialLoopWrongType : Expr :=
  App (App (Val (slice.forRange CredentialRow.ty)) (Var "$range"))
    (Lam "$key" (credentialBodyWrongType (Var "c") (Var "row") (Var "revision")
      (Var "$res0") (Var "$res1") (Var "$res2")))

def credentialLoopWrongMap : Expr :=
  App (App (Val (slice.forRange CredentialRow.ty)) (Var "$range"))
    (Lam "$key" (credentialBodyWrongMap (Var "c") (Var "row") (Var "revision")
      (Var "$res0") (Var "$res1") (Var "$res2")))

def credentialBody (c_ptr row_ptr revision_ptr res0 res1 res2 : Loc) : GoFunc :=
  func.mk BAnon "$key" (credentialBodyExpr (Val #c_ptr) (Val #row_ptr) (Val #revision_ptr)
    (Val #res0) (Val #res1) (Val #res2))

end quote

end Perennial.CipherBridge
