/-
The body of the view loop of `compile`, for one row: it stores the key and the view, runs the
guard, and either `continue`s or inserts the policy.
-/

module

public import CipherProof.Proof.Guard
public import CipherProof.Proof.Tree

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section body
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The loop body as Goose writes it, over the four locals it captures. In `compile` they are
variables; when the loop runs they are the addresses `viewBody` gives. -/
def viewBodyExpr (view key p id : Expr) : Expr :=
  (Lam "$value"
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (App (Val (GoInstruction (GoLoad (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty)))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy.ty go!"cedar"))) p))
  (App (Val doExecute)
  (App (App (App (Val (map.insert github_com.cedar_policy.cedar_go.PolicyID.ty)) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.PolicyMap.ty))) view)) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.PolicyID.ty))) id)) (Var "$r0"))))))
  (If (If (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsActionScopeNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Action"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy.ty) go!"tree"))) p) (Val #())))))
  (Let "$a1" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty go!"action"))) key))
  (App (App (App (Val (GoInstruction (FuncResolve github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch []))) (Val #())) (Var "$a0")) (Var "$a1"))))) (Val #true) (App (Val (GoInstruction (GoUnOp GoNot go.bool))) (Let "$a0" (App (Val (GoInstruction (Convert github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty github_com.cedar_policy.cedar_go.x.exp.ast.IsScopeNode.ty))) (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.x.exp.ast.IsResourceScopeNode.ty))) (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty go!"Resource"))) (App (App (Val (GoInstruction (MethodResolve (go.GoType.PointerType github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy.ty) go!"tree"))) p) (Val #())))))
  (Let "$a1" (App (Val (GoInstruction (GoLoad github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (App (Val (GoInstruction (StructFieldRef github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty go!"resource"))) key))
  (App (App (App (Val (GoInstruction (FuncResolve github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch []))) (Val #())) (Var "$a0")) (Var "$a1"))))))
  (App (Val doContinue) (Val #()))
  (App (Val doExecute)
  (Val #()))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty))) (Pair key (Var "$key")))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore github_com.cedar_policy.cedar_go.PolicyMap.ty))) (Pair view (Var "$value"))))))

/-- The closure `map.forRange` is given, once the four locals have addresses. -/
def viewBody (view_ptr key_ptr p_ptr id_ptr : Loc) : GoFunc :=
  func.mk BAnon "$key" (viewBodyExpr (Val #view_ptr) (Val #key_ptr) (Val #p_ptr) (Val #id_ptr))

/-- What the body reads and writes: the two range variables, the row's id, the row's policy `pv`
at `p_ptr`, and the syntax tree `tl` of the cedar policy it holds, of which `scopes` are the action
and resource scopes. -/
def bodyOwns (view_ptr key_ptr p_ptr id_ptr tl : Loc)
    (pv : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy) (id : GoPolicyID)
    (scopes : GoInterface × GoInterface) : IProp GF :=
  iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
    (∃ w : Loc, view_ptr ↦ w) ∗ (∃ w : GoResourceKey, key_ptr ↦ w) ∗ id_ptr ↦ id ∗
    p_ptr ↦ pv ∗ structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦ tl ∗
    structFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy go!"Action" tl ↦ scopes.1 ∗
    structFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy go!"Resource" tl ↦ scopes.2)

/-- `cedar.PolicyID` is an alias of `types.PolicyID`, and what is known of the type is stated of
the second name. -/
theorem policyID_ty_eq : github_com.cedar_policy.cedar_go.PolicyID.ty =
    github_com.cedar_policy.cedar_go.types.PolicyID.ty := by
  with_unfolding_all rfl

/-- A policy id is a safe map key: it is a Go string, and `==` on it is equality. -/
instance safeMapKey_policyID (id : GoPolicyID) :
    SafeMapKey (GF := GF) github_com.cedar_policy.cedar_go.PolicyID.ty id where
  key_ok := trivial
  wp_go_eq_map_key k' _ s E Φ := by
    rw [policyID_ty_eq]
    iintro HΦ
    wp_auto
    iapply HΦ

/-- One run of the body at key `k`: the view gets the row's policy when `GoKeeps` holds at `k`, and
keeps what it had when it does not. Everything the body borrowed comes back. -/
theorem wp_view_body (view_ptr key_ptr p_ptr id_ptr tl : Loc)
    (pv : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy) (id : GoPolicyID)
    (scopes : GoInterface × GoInterface)
    (h₁ : ScopeTyped scopes.1) (h₂ : ScopeTyped scopes.2)
    (k : GoResourceKey) (v : Loc) (m : GMap GoPolicyID Loc) (Q : IProp GF) (Ψ : val → IProp GF) :
    ⊢ (∀ m' : GMap GoPolicyID Loc, ⌜viewStepped k scopes id pv.cedar' m' m⌝ -∗ v ↦$ m' -∗
        bodyOwns view_ptr key_ptr p_ptr id_ptr tl pv id scopes -∗ Q) -∗
      (v ↦$ m : IProp GF) -∗ bodyOwns view_ptr key_ptr p_ptr id_ptr tl pv id scopes -∗
      WP (App (App (Val #(viewBody view_ptr key_ptr p_ptr id_ptr)) (Val #k)) (Val #v))
        {{ r, forMapPostcondition Q Ψ r }} := by
  simp only [bodyOwns]
  iintro HQ Hv ⟨#Hinit, ⟨%w, view⟩, ⟨%w', key⟩, id, p, ast, action, resource⟩
  unfold viewBody viewBodyExpr
  wp_auto
  wp_apply (wp_Policy_tree p_ptr pv tl (DFrac.own 1) (DFrac.own 1)) $$ [p ast]
  · iframe
  iintro ⟨p, ast⟩
  wp_auto
  wp_apply (wp_scopeCanMatch_go scopes.1 k.action' h₁) $$ Hinit
  iintro %r₁ %hr₁
  have skip (hno : ¬ GoKeeps k scopes) : viewStepped k scopes id pv.cedar' m m :=
    Or.inr ⟨hno, rfl⟩
  cases r₁ with
  | false =>
    have hno : ¬ GoKeeps k scopes := fun h => by
      have := hr₁.mpr h.1
      cases this
    wp_auto
    unfold forMapPostcondition
    ileft
    isplitr
    · ipureintro; rfl
    iapply HQ $$ %m [] Hv
    · ipureintro; exact skip hno
    iframe Hinit
    iframe
  | true =>
    wp_auto
    wp_apply (wp_Policy_tree p_ptr pv tl (DFrac.own 1) (DFrac.own 1)) $$ [p ast]
    · iframe
    iintro ⟨p, ast⟩
    wp_auto
    wp_apply (wp_scopeCanMatch_go scopes.2 k.resource' h₂) $$ Hinit
    iintro %r₂ %hr₂
    cases r₂ with
    | false =>
      have hno : ¬ GoKeeps k scopes := fun h => by
        have := hr₂.mpr h.2
        cases this
      wp_auto
      unfold forMapPostcondition
      ileft
      isplitr
      · ipureintro; rfl
      iapply HQ $$ %m [] Hv
      · ipureintro; exact skip hno
      iframe Hinit
      iframe
    | true =>
      have hyes : GoKeeps k scopes := ⟨hr₁.mp rfl, hr₂.mp rfl⟩
      wp_auto
      wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.PolicyID.ty v m id pv.cedar') $$ Hv
      iintro Hv
      wp_auto
      unfold forMapPostcondition
      iright
      ileft
      isplitr
      · ipureintro; rfl
      iapply HQ $$ %(GMap.insert id pv.cedar' m) [] Hv
      · ipureintro; exact Or.inl ⟨hyes, rfl⟩
      iframe Hinit
      iframe

end body

end Perennial.CipherBridge
