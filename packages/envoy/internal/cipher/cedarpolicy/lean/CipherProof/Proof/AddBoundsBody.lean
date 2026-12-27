/-
The closure `add` of `addBounds` and the bodies of its two loops (`snapshot.go:267-291`), quoted from the translated
text, with each local that they capture as a parameter. `Controls/AddBoundsBodyInAddBounds.lean` finds each of them
in the translated `addBounds` once, and none of the altered copies that are defined beside them.
-/
module

public import CipherProof.Proof.Covers

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section quote
variable [GooseExts] [GoGlobalContext]

/-- The closure `add` of `(*Compiled).addBounds` (`snapshot.go:267-274`), over the two cells
it captures: the `limits` map it writes and the `b` the caller passed. It reads the entry
at `id` (the zero `bounds` where there is none, which is what `map.lookup1` answers), takes
the maximum of each number and the `or` of `uncapped`, and writes the entry back. The three
field names are parameters so that a control can move one bound to another field. -/
def addClosureExprOf (judgeField grantField uncappedField : GoString) (limits b : Expr) : Expr :=
  (Lam "id"
  (Seq (App (Val exceptionDo)
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$r0" (App (App (Val (map.lookup1 _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) limits)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id")))
  (Let "current" (App (Val (GoInstruction (GoAlloc bounds.ty))) (App (Val (GoInstruction (GoZeroVal bounds.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$v0" (Let "$a0" (App (Val (GoInstruction (GoLoad go.uint32))) (App (Val (GoInstruction (StructFieldRef bounds.ty judgeField))) (Var "current")))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.uint32))) (App (Val (GoInstruction (StructFieldRef bounds.ty judgeField))) b))
  (App (App (App (Val (GoInstruction (FuncResolve go.max [go.uint32, go.uint32]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$v1" (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.time.Duration.ty))) (App (Val (GoInstruction (StructFieldRef bounds.ty grantField))) (Var "current")))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.time.Duration.ty))) (App (Val (GoInstruction (StructFieldRef bounds.ty grantField))) b))
  (App (App (App (Val (GoInstruction (FuncResolve go.max [_root_.Perennial.time.Duration.ty, _root_.Perennial.time.Duration.ty]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$v2" (If (App (Val (GoInstruction (GoLoad go.bool))) (App (Val (GoInstruction (StructFieldRef bounds.ty uncappedField))) (Var "current"))) (Val #true) (App (Val (GoInstruction (GoLoad go.bool))) (App (Val (GoInstruction (StructFieldRef bounds.ty uncappedField))) b)))
  (App (Val (GoInstruction (CompositeLiteral bounds.ty))) (LiteralValue [(KeyedElement (some (KeyField judgeField)) (ElementExpression go.uint32 (Var "$v0"))), (KeyedElement (some (KeyField grantField)) (ElementExpression _root_.Perennial.time.Duration.ty (Var "$v1"))), (KeyedElement (some (KeyField uncappedField)) (ElementExpression go.bool (Var "$v2")))])))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) limits)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))) (Var "$r0"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore bounds.ty))) (Pair (Var "current") (Var "$r0")))))))))
  (Val #())))

/-- The body of the loop over `c.credentials` (`snapshot.go:280-285`): the key names an entity,
the resource scope is asked about it, and `add` is called when the scope covers it. The
entity type and the scope's third argument are parameters, for the controls. -/
def credBoundsBodyOf (ety : GoString) (parentArg : Expr) (scope name add : Expr) : Expr :=
  (Lam "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$a0" (Val #(ety))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) name)
  (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) scope))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$a2" parentArg
  (App (App (App (App (Val (GoInstruction (FuncResolve scopeCovers []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2")))))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) add) (Var "$a0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "id") (Var "$r0")))))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.string))) (Pair name (Var "$key")))))))

/-- The body of the loop over `c.profiles` (`snapshot.go:286-291`): the same, and it also
stores the row, whose credential the real parent argument names. -/
def profBoundsBodyOf (ety : GoString) (parentArg : Expr) (scope name p add : Expr) : Expr :=
  (Lam "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$a0" (Val #(ety))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) name)
  (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) scope))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$a2" parentArg
  (App (App (App (App (Val (GoInstruction (FuncResolve scopeCovers []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2")))))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) add) (Var "$a0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "id") (Var "$r0")))))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.string))) (Pair name (Var "$key")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.sjawhar.envoy.«internal».cipher.policyrev.ProfileRow.ty))) (Pair p (Var "$value")))))))

/-- The zero entity, which the credential loop passes as the parent. -/
def zeroUidExpr : Expr :=
  App (Val (GoInstruction (CompositeLiteral
    _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (LiteralValue [])

/-- The parent the profile loop passes: the entity of the row's credential. -/
def credParentExpr (pety : GoString) (p : Expr) : Expr :=
  (Let "$a0" (Val #(pety))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.sjawhar.envoy.«internal».cipher.policyrev.ProfileRow.ty pety))) p))
  (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0")) (Var "$a1"))))

/-- The closure as it stands in `addBounds`. -/
def addClosureExpr (limits b : Expr) : Expr :=
  addClosureExprOf go!"judge" go!"grant" go!"uncapped" limits b

/-- Control: the judge bound stored under the grant field. -/
def addClosureWrongField (limits b : Expr) : Expr :=
  addClosureExprOf go!"grant" go!"grant" go!"uncapped" limits b

/-- The credential loop's body as it stands. -/
def credBoundsBodyExpr (scope name add : Expr) : Expr :=
  credBoundsBodyOf go!"Credential" zeroUidExpr scope name add

/-- Control: the credential loop keyed by a `Profile` entity. -/
def credBoundsBodyWrongType (scope name add : Expr) : Expr :=
  credBoundsBodyOf go!"Profile" zeroUidExpr scope name add

/-- The profile loop's body as it stands. -/
def profBoundsBodyExpr (scope name p add : Expr) : Expr :=
  profBoundsBodyOf go!"Profile" (credParentExpr go!"Credential" p) scope name p add

/-- Control: the profile loop keyed by a `Credential` entity. -/
def profBoundsBodyWrongType (scope name p add : Expr) : Expr :=
  profBoundsBodyOf go!"Credential" (credParentExpr go!"Credential" p) scope name p add

/-- Control: the profile loop asking with no parent, which would drop the `in` scopes. -/
def profBoundsBodyNoParent (scope name p add : Expr) : Expr :=
  profBoundsBodyOf go!"Profile" zeroUidExpr scope name p add

/-- The credential loop's body as the `GoFunc` a map range is given. -/
def credBoundsFunc (scope name add : Expr) : GoFunc :=
  func.mk BAnon "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$a0" (Val #(go!"Credential"))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) name)
  (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) scope))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$a2" zeroUidExpr
  (App (App (App (App (Val (GoInstruction (FuncResolve scopeCovers []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2")))))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) add) (Var "$a0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "id") (Var "$r0")))))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.string))) (Pair name (Var "$key"))))))

/-- The profile loop's body as the `GoFunc` a map range is given. -/
def profBoundsFunc (scope name p add : Expr) : GoFunc :=
  func.mk BAnon "$key"
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$a0" (Val #(go!"Profile"))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) name)
  (App (App (App (Val (GoInstruction (FuncResolve uid []))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (GoZeroVal _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (If (Let "$a0" (App (Val (GoInstruction (Convert _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) scope))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$a2" (credParentExpr go!"Credential" p)
  (App (App (App (App (Val (GoInstruction (FuncResolve scopeCovers []))) (Val #())) (Var "$a0")) (Var "$a1")) (Var "$a2")))))
  (App (Val doExecute)
  (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (App (App (Val (GoInstruction (GoLoad (go.GoType.FunctionType (go.signature.Signature [_root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty] false []))))) add) (Var "$a0"))))
  (App (Val doExecute)
  (Val #())))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Pair (Var "id") (Var "$r0")))))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.string))) (Pair name (Var "$key")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore _root_.Perennial.github_com.sjawhar.envoy.«internal».cipher.policyrev.ProfileRow.ty))) (Pair p (Var "$value"))))))

end quote

end Perennial.CipherBridge
