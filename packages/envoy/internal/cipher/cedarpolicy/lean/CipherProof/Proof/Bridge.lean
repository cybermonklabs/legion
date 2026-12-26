/-
Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy` and the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names.
-/

module

public import CipherProof.Statements.Bridge
public import Perennial.Code.github_com.sjawhar.envoy.internal.cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.sjawhar.envoy.internal.cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.x.exp.ast
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.types
public import Perennial.Golang.Theory
public import Perennial.Proof.ProofPrelude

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
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]

/-- `define_is_pkg_init` builds a package's fact from `pkgImportedPkgs`, so a package's
instance needs one for each package it imports, and the instances come in dependency order:
`types`, then `x/exp/ast`, which imports it, then the envoy package, which imports both. With
`translate = ["!*"]` the two cedar-go packages contribute types and no functions, so they have
no initializer and no package-level variable, and their fact is `True`. These are definitions
this project chooses, as the envoy package's own is, not facts about cedar-go. -/
instance types_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types :=
  define_is_pkg_init iprop(True)

instance types_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types :=
  build_get_is_pkg_init_wf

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

/-! The widened translation gives the envoy package more imports, and `define_is_pkg_init`
needs one instance per imported package. These are the packages this project translates and
Perennial does not carry: cedar-go's root, the three envoy packages `compile`'s signature
reaches, and `cmp`. Each is translated with no function body or with bodies that read no
package-level variable, so each fact is `True`, in dependency order as above. -/

/-! `internal/eval` does have package-level variables in the Go, its error values. No function of it
is translated, so nothing here can read one. A proof about a function that does needs a real fact
in place of `True`. The root package imports it for the type of a field of `Policy`. -/

instance cedarGoEval_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal.eval :=
  define_is_pkg_init iprop(True)

instance cedarGoEval_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal.eval :=
  build_get_is_pkg_init_wf

instance cedarGo_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go :=
  define_is_pkg_init iprop(True)

instance cedarGo_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go :=
  build_get_is_pkg_init_wf

instance cmp_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.cmp :=
  define_is_pkg_init iprop(True)

instance cmp_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.cmp :=
  build_get_is_pkg_init_wf

instance record_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.record :=
  define_is_pkg_init iprop(True)

instance record_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.record :=
  build_get_is_pkg_init_wf

instance policy_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.policy :=
  define_is_pkg_init iprop(True)

instance policy_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.policy :=
  build_get_is_pkg_init_wf

instance policyrev_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.policyrev :=
  define_is_pkg_init iprop(True)

instance policyrev_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.policyrev :=
  build_get_is_pkg_init_wf


/-- `math/bits`, `errors`, `fmt` and `slices` are all replaced here: this project translates
them from Go 1.27.3 with one or two functions kept, in place of Perennial's 1.26.11 copies, so
Perennial's proof modules for them are about functions these translations do not carry. Their
facts are declared here for the same reason as the others, and not taken from Perennial. They
are in dependency order: `math/bits` before `slices`, which reaches `bits.Len`, and `errors`
before `fmt`, which reaches `errors.New`. -/
instance mathBits_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.math.bits :=
  define_is_pkg_init iprop(True)

instance mathBits_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.math.bits :=
  build_get_is_pkg_init_wf

instance errors_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.errors :=
  define_is_pkg_init iprop(True)

instance errors_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.errors :=
  build_get_is_pkg_init_wf

instance fmt_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.fmt :=
  define_is_pkg_init iprop(True)

instance fmt_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.fmt :=
  build_get_is_pkg_init_wf

/-- `slices` here is this project's translation from Go 1.27.3 with `SortFunc` alone kept, in
place of Perennial's 1.26.11 copy, so Perennial's proof module for it is about functions this
translation does not carry. The fact is declared here for the same reason as the others, and
not taken from Perennial. -/
instance slices_isPkgInit_inst : IsPkgInit (IProp GF) pkg_id.slices :=
  define_is_pkg_init iprop(True)

instance slices_get_isPkgInit_wf_inst : GetIsPkgInitWf (IProp GF) pkg_id.slices :=
  build_get_is_pkg_init_wf

/-- `scopeCanMatch` reads no package-level variable, so this package's initialisation carries
nothing. -/
instance isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy :=
  define_is_pkg_init iprop(True)

instance get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy :=
  build_get_is_pkg_init_wf

/-- A scope node of any type other than `ScopeTypeEq`: the type assertion fails, `exact` is
false, and `!exact` answers `true` without reading the entity. -/
theorem wp_scopeCanMatch_other (t : go.GoType) (v : val) (ge : GoEntityUID)
    (hne : t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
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
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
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
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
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
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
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
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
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
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.internal.cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.internal.cipher.cedarpolicy.scopeCanMatch))
        (Val #g)) (Val #ge))
    {{ (r' : Bool), RET #r'; ⌜r' = _root_.CipherProof.canMatch
        (_root_.CipherProof.resourceEqBound r) uid⌝ }} := by
  cases r with
  | resourceScope s =>
    simp only [ResourceScopeHolds] at hr
    exact wp_scopeCanMatch g s ge uid hp hcol hr he

end proof

end Perennial.CipherBridge
