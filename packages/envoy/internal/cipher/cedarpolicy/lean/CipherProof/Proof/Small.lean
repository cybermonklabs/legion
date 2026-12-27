/-
Our own small functions that `compile` calls for each row, on their translated bodies.
-/
module

public import CipherProof.Proof.Tree
public import CipherProof.Proof.Guard

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section small
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- `types.NewEntityUID` builds the entity of its two arguments. -/
theorem wp_NewEntityUID (ty id : GoString) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.types }}
      (App (App (Val (@! github_com.cedar_policy.cedar_go.types.NewEntityUID)) (Val #ty)) (Val #id))
    {{ RET #(github_com.cedar_policy.cedar_go.types.EntityUID.mk ty id); (True : IProp GF) }} := by
  wp_start
  wp_auto
  iapply HΦ
  itrivial

/-- `uid` builds the entity of its two arguments. -/
theorem wp_uid (ty id : GoString) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.uid))
        (Val #ty)) (Val #id))
    {{ RET #(github_com.cedar_policy.cedar_go.types.EntityUID.mk ty id); (True : IProp GF) }} := by
  wp_start
  wp_auto
  wp_apply wp_NewEntityUID
  iapply HΦ
  itrivial

/-- What `Effect` answers: the word for the effect the policy's syntax tree has. -/
def effectWord (eff : Bool) : GoString := if eff then go!"permit" else go!"forbid"

/-- `(*Policy).Effect` answers the word for the effect of the policy's tree, and gives back what it
read. -/
theorem wp_Policy_Effect (p_ptr tl : Loc)
    (pv : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy) (eff : Bool)
    (dq dq' dq'' : DFrac) (Ψ : val → IProp GF) :
    ⊢ ((p_ptr ↦{dq} pv : IProp GF) ∗
        structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦{dq'} tl ∗
        structFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy go!"Effect" tl ↦{dq''} eff) -∗
      (((p_ptr ↦{dq} pv : IProp GF) ∗
        structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦{dq'} tl ∗
        structFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Policy go!"Effect" tl ↦{dq''} eff) -∗
        Ψ #(effectWord eff)) -∗
      WP (App (Val #(methods
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Policy.ty.PointerType
        go!"Effect" #p_ptr)) (Val #())) {{ Ψ }} := by
  iintro Hpre HΦ
  icases Hpre with ⟨Hp, Hast, Heff⟩
  wp_method_call
  wp_call
  wp_auto
  wp_method_call
  wp_call
  wp_auto
  wp_apply (wp_Policy_tree _ pv tl _ dq') $$ [p Hast]
  · iframe
  iintro ⟨p, Hast⟩
  wp_auto
  cases eff
  · simp only [effectWord, Bool.false_eq_true, ↓reduceIte]
    wp_auto
    wp_end
  · simp only [effectWord, ↓reduceIte]
    wp_auto
    wp_end

end small

end Perennial.CipherBridge

