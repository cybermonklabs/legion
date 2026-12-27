/-
Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy` and the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names.
-/

module

public import CipherProof.Statements.Bridge
public import Perennial.Code.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.x.exp.ast
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.types
public import Perennial.Golang.Theory
public import Perennial.Proof.ProofPrelude
public import Perennial.Proof.cmp.Base
public import Perennial.Proof.errors.Base
public import Perennial.Proof.fmt.Base
public import Perennial.Proof.math.bits.Base
public import Perennial.Proof.slices.Base
public import Perennial.Proof.sync.Base
public import Perennial.Proof.time.Base
public import CipherProof.Proof.CedarState

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open Cedar.Spec

section proof
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

/-! ### What each package holds once it is initialised

`define_is_pkg_init` builds a package's fact from the facts of the packages it imports, so these come
in dependency order. `cmp`, `errors`, `math/bits`, `slices`, `sync`, `time` and `internal/stringslite` are
Perennial's own modules, and their facts are the ones Perennial proves. `fmt` and `strconv` are
translated from the Go that builds the program, and Perennial's proofs of them are ported to that.

A fact says what has to be shown. That a package's initialiser establishes it is a theorem, and of the
packages below `types` and `x/exp/ast` have one (`Proof/Initialised.lean`). -/

instance types_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types :=
  define_is_pkg_init cedarGoTypesState

instance types_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types :=
  build_get_is_pkg_init_wf

/-! `x/exp/ast`, `ast`, the root and `x/exp/schema/resolved` declare no package-level variable and no
`init` in cedar-go v1.9.4, so `True` is all there is to say of them. -/

instance ast_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast :=
  define_is_pkg_init iprop(True)

instance ast_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast :=
  build_get_is_pkg_init_wf

instance cedarGoAst_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.ast :=
  define_is_pkg_init iprop(True)

instance cedarGoAst_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.ast :=
  build_get_is_pkg_init_wf

instance cedarGoResolved_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.schema.resolved :=
  define_is_pkg_init iprop(True)

instance cedarGoResolved_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.schema.resolved :=
  build_get_is_pkg_init_wf

/-- `internal/eval`'s ten error values. -/
instance cedarGoEval_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.«internal».eval :=
  define_is_pkg_init cedarGoEvalState

instance cedarGoEval_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.«internal».eval :=
  build_get_is_pkg_init_wf

instance cedarGoValidate_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.schema.validate :=
  define_is_pkg_init cedarGoValidateState

instance cedarGoValidate_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.schema.validate :=
  build_get_is_pkg_init_wf

instance cedarGo_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go :=
  define_is_pkg_init iprop(True)

instance cedarGo_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go :=
  build_get_is_pkg_init_wf

instance regexp_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.regexp :=
  define_is_pkg_init regexpState

instance regexp_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.regexp :=
  build_get_is_pkg_init_wf

/-- A debt. `record` has package-level variables, and this says nothing of them. -/
instance record_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.record :=
  define_is_pkg_init iprop(True)

instance record_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.record :=
  build_get_is_pkg_init_wf

/-- A debt. `policy` has package-level variables, and this says nothing of them. -/
instance policy_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.policy :=
  define_is_pkg_init iprop(True)

instance policy_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.policy :=
  build_get_is_pkg_init_wf

/-- A debt. `jsontext` has package-level variables, and this says nothing of them. Only its types are
translated, so its initialiser has no body here and cannot be proved to establish more. -/
instance jsontext_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.encoding.json.jsontext :=
  define_is_pkg_init iprop(True)

instance jsontext_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.encoding.json.jsontext :=
  build_get_is_pkg_init_wf

/-- A debt, as `jsontext`'s is. -/
instance json_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.encoding.json :=
  define_is_pkg_init iprop(True)

instance json_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.encoding.json :=
  build_get_is_pkg_init_wf

instance policyrev_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.policyrev :=
  define_is_pkg_init policyrevState

instance policyrev_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.policyrev :=
  build_get_is_pkg_init_wf

/-- This package's four variables: the schema's text, the pattern of a policy id, and the two functions
that load the schema and the validator. It does not yet say what the text or the functions are. -/
instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy :=
  define_is_pkg_init iprop(
    holds GoSlice github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.schemaText ∗
    holds Loc github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.policyID ∗
    holds GoFunc github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.loadSchema ∗
    holds GoFunc github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.loadValidator)

instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy :=
  build_get_is_pkg_init_wf

/-- A scope node of any type other than `ScopeTypeEq`: the type assertion fails, `exact` is
false, and `!exact` answers `true` without reading the entity. -/
theorem wp_scopeCanMatch_other (t : go.GoType) (v : val) (ge : GoEntityUID)
    (hne : t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #(interface.mkOk t v))) (Val #ge))
    {{ (r : Bool), RET #r; ⌜r = true⌝ }} := by
  wp_start
  repeat' (first
    | wp_auto
    | simp only [hne, ↓reduceIte, decide_false]
    | wp_if_destruct)
  all_goals
    iapply HΦ
    ipureintro
    simp_all

/-- A nil scope node: the type assertion fails as it does for a wrong type, so the answer is
`true`. With `wp_scopeCanMatch_other` and `wp_scopeCanMatch_eq` this covers every value the Go
can be given, a dynamic type outside `x/exp/ast` included. -/
theorem wp_scopeCanMatch_nil (ge : GoEntityUID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #(interface.nil : GoInterface))) (Val #ge))
    {{ (r : Bool), RET #r; ⌜r = true⌝ }} := by
  wp_start
  repeat' (first
    | wp_auto
    | simp only [↓reduceIte, decide_false]
    | wp_if_destruct)
  all_goals
    iapply HΦ
    ipureintro
    simp_all

/-- An equality scope: the type assertion gives the node's entity, and the answer is the Go
equality of that entity with the one asked about. -/
theorem wp_scopeCanMatch_eq (e ge : GoEntityUID) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #(interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
          #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e))))
        (Val #ge))
    {{ (r : Bool), RET #r;
        ⌜r = (decide (e.Type' = ge.Type') && decide (e.ID' = ge.ID'))⌝ }} := by
  wp_start
  repeat' (first
    | wp_auto
    | wp_if_destruct)
  all_goals
    iapply HΦ
    ipureintro
    simp_all

/-- The Boolean `scopeCanMatch` returns for a scope node that holds the Cedar scope `s`, and
the entity that holds `uid`: `CipherProof.canMatch` of that scope's equality bound.

This is the step the policy-subset proof needs of the Go: `CipherProof.cipher_slice_sound` is
about `canMatch (actionEqBound …)` and `canMatch (resourceEqBound …)`, and `compile` computes
them with this function. -/
theorem wp_scopeCanMatch (g : GoInterface) (s : Scope) (ge : GoEntityUID) (uid : EntityUID)
    (hp : uid.ty.path = []) (hcol : ':' ∉ uid.ty.id.toList)
    (hs : ScopeHolds g s) (he : EntityUIDHolds ge uid) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #g)) (Val #ge))
    {{ (r : Bool), RET #r; ⌜r = _root_.CipherProof.canMatch (Scope.eqBound s) uid⌝ }} := by
  cases s with
  | any =>
    simp only [ScopeHolds] at hs
    subst hs
    exact wp_scopeCanMatch_other _ _ ge all_ne_eq
  | eq u =>
    simp only [ScopeHolds] at hs
    obtain ⟨e, heb, rfl⟩ := hs
    rw [show _root_.CipherProof.canMatch (Scope.eqBound (.eq u)) uid =
        (decide (e.Type' = ge.Type') && decide (e.ID' = ge.ID')) from
      (EntityUIDHolds.fields_beq hp hcol heb he).symm]
    exact wp_scopeCanMatch_eq e ge
  | mem u =>
    simp only [ScopeHolds] at hs
    obtain ⟨e, -, rfl⟩ := hs
    exact wp_scopeCanMatch_other _ _ ge in_ne_eq
  | is t =>
    simp only [ScopeHolds] at hs
    obtain ⟨p, -, rfl⟩ := hs
    exact wp_scopeCanMatch_other _ _ ge is_ne_eq
  | isMem t u =>
    simp only [ScopeHolds] at hs
    obtain ⟨p, e, -, -, rfl⟩ := hs
    exact wp_scopeCanMatch_other _ _ ge isIn_ne_eq

/-- The action scope's case: `action in [...]` is `ScopeTypeInSet`, for which the Go answers
`true`, as `CipherProof.actionEqBound` answers `none`. -/
theorem wp_scopeCanMatch_action (g : GoInterface) (a : ActionScope) (ge : GoEntityUID)
    (uid : EntityUID) (hp : uid.ty.path = []) (hcol : ':' ∉ uid.ty.id.toList)
    (ha : ActionScopeHolds g a) (he : EntityUIDHolds ge uid) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #g)) (Val #ge))
    {{ (r : Bool), RET #r; ⌜r = _root_.CipherProof.canMatch
        (_root_.CipherProof.actionEqBound a) uid⌝ }} := by
  cases a with
  | actionScope s =>
    simp only [ActionScopeHolds] at ha
    exact wp_scopeCanMatch g s ge uid hp hcol ha he
  | actionInAny us =>
    simp only [ActionScopeHolds] at ha
    obtain ⟨sl, rfl⟩ := ha
    exact wp_scopeCanMatch_other _ _ ge inSet_ne_eq

/-- The resource scope's case. -/
theorem wp_scopeCanMatch_resource (g : GoInterface) (r : ResourceScope) (ge : GoEntityUID)
    (uid : EntityUID) (hp : uid.ty.path = []) (hcol : ':' ∉ uid.ty.id.toList)
    (hr : ResourceScopeHolds g r) (he : EntityUIDHolds ge uid) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.scopeCanMatch))
        (Val #g)) (Val #ge))
    {{ (r' : Bool), RET #r'; ⌜r' = _root_.CipherProof.canMatch
        (_root_.CipherProof.resourceEqBound r) uid⌝ }} := by
  cases r with
  | resourceScope s =>
    simp only [ResourceScopeHolds] at hr
    exact wp_scopeCanMatch g s ge uid hp hcol hr he

end proof

end Perennial.CipherBridge
