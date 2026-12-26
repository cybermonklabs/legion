module

public import CipherProof.Proof.Bridge

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section init
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [GoSemanticsFunctions] [go.PreSemantics]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

/--
`x/exp/ast`'s initializer establishes its fact.

The package has no package-level variable — `x/exp/ast`'s Go source at v1.9.4 declares none in
`annotation.go`, `node.go`, `operator.go`, `policy.go`, `scope.go`, `value.go` or `variable.go` —
so `True` is what its fact says, as Perennial says of `bytes` and `cmp`. What was missing was
this: that the initializer establishes it.

Its one import is `types`, and that package's initializer is **not** proved: it is the hypothesis
`htypes`, so the debt stays visible in the statement rather than disappearing into a `True`.
-/
theorem ast_wp_initialize' (g : GoString → IProp GF)
    (Hinit : GetIsPkgInitProp pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast g)
    (htypes : ∀ g' : GoString → IProp GF,
      GetIsPkgInitProp pkg_id.github_com.cedar_policy.cedar_go.types g' →
      {{ ownInitializing (GF := GF) g' }}
        (App (Val github_com.cedar_policy.cedar_go.types.initialize') (Val #()))
      {{ RET #(); ownInitializing g' ∗
          isPkgInit (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types }}) :
    {{ ownInitializing (GF := GF) g }}
      (App (Val github_com.cedar_policy.cedar_go.x.exp.ast.initialize') (Val #()))
    {{ RET #(); ownInitializing g ∗
        isPkgInit (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast }} := by
  wp_start as Hown
  iapply wp_package_init (heq := Hinit.1) $$ [Hown] HΦ
  iframe Hown
  iintro Hown
  wp_auto
  wp_apply (htypes _ Hinit.2.1) $$ Hown as ⟨Hown, #Htypes⟩
  iframe Hown
  is_pkg_init_finish

end init

end Perennial.CipherBridge
