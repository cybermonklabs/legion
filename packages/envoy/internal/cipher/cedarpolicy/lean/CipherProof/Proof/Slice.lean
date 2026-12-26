/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).
-/

module

public import CipherProof.Statements.Slice
public import Cedar.Thm.Authorization.Authorizer
public import Cedar.Thm.Authorization.PolicySlice
public import Cedar.Thm.PolicySlice
import all Cedar.Spec.Policy

@[expose] public section

namespace CipherProof

open Cedar.Spec Cedar.Thm

theorem action_scope_of_cannot_match {scope : ActionScope} {uid : EntityUID} :
  canMatch (actionEqBound scope) uid = false →
  ∃ uid', scope = .actionScope (.eq uid') ∧ uid' ≠ uid
:= by
  intro h
  cases scope with
  | actionInAny _ => simp [canMatch, actionEqBound] at h
  | actionScope s =>
    cases s with
    | eq uid' =>
      refine ⟨uid', rfl, ?_⟩
      simp only [actionEqBound, Scope.eqBound, canMatch] at h
      intro heq
      subst heq
      simp at h
    | any       => simp [canMatch, actionEqBound, Scope.eqBound] at h
    | mem _     => simp [canMatch, actionEqBound, Scope.eqBound] at h
    | is _      => simp [canMatch, actionEqBound, Scope.eqBound] at h
    | isMem _ _ => simp [canMatch, actionEqBound, Scope.eqBound] at h

theorem resource_scope_of_cannot_match {rs : ResourceScope} {uid : EntityUID} :
  canMatch (resourceEqBound rs) uid = false →
  ∃ uid', rs = .resourceScope (.eq uid') ∧ uid' ≠ uid
:= by
  intro h
  cases rs with
  | resourceScope s =>
    cases s with
    | eq uid' =>
      refine ⟨uid', rfl, ?_⟩
      simp only [resourceEqBound, Scope.eqBound, canMatch] at h
      intro heq
      subst heq
      simp at h
    | any       => simp [canMatch, resourceEqBound, Scope.eqBound] at h
    | mem _     => simp [canMatch, resourceEqBound, Scope.eqBound] at h
    | is _      => simp [canMatch, resourceEqBound, Scope.eqBound] at h
    | isMem _ _ => simp [canMatch, resourceEqBound, Scope.eqBound] at h

/--
Upstream's `satisfied_implies_resource_scope` and `error_implies_resource_scope_in`
weaken an `eq` scope to `inₑ request.resource uid entities`, and membership does
not give the equality back. These two lemmas run the other way, from a named
entity the request does not carry to a scope that evaluates to `false`, so no
equality has to be recovered.
-/
theorem action_eq_scope_evaluates_false {uid : EntityUID} {req : Request} {entities : Entities} :
  uid ≠ req.action →
  evaluate (ActionScope.toExpr (.actionScope (.eq uid))) req entities = .ok false
:= by
  intro h
  have h' : ¬ (req.action = uid) := fun heq => h heq.symm
  simp [ActionScope.toExpr, Scope.toExpr, Var.eqEntityUID, evaluate, apply₂, h']

theorem resource_eq_scope_evaluates_false {uid : EntityUID} {req : Request} {entities : Entities} :
  uid ≠ req.resource →
  evaluate (ResourceScope.toExpr (.resourceScope (.eq uid))) req entities = .ok false
:= by
  intro h
  have h' : ¬ (req.resource = uid) := fun heq => h heq.symm
  simp [ResourceScope.toExpr, Scope.toExpr, Var.eqEntityUID, evaluate, apply₂, h']

/--
A dropped policy evaluates to `false`, not merely to "not `true`": that is the
`IsSoundPolicySliceFalseDef` half of upstream's soundness condition, and it
rules out an error as well as a satisfied policy.
-/
theorem dropped_policy_evaluates_false {req : Request} {entities : Entities} {p : Policy} :
  cipherKeeps req.action req.resource p = false →
  evaluate p.toExpr req entities = .ok false
:= by
  intro h
  cases hact : canMatch (actionEqBound p.actionScope) req.action with
  | false =>
    obtain ⟨a, ha, hne⟩ := action_scope_of_cannot_match hact
    apply action_scope_false_then_policy_false
    rw [ha]
    exact action_eq_scope_evaluates_false hne
  | true =>
    simp only [cipherKeeps, hact, Bool.true_and] at h
    obtain ⟨r, hr, hne⟩ := resource_scope_of_cannot_match h
    apply resource_scope_false_then_policy_false
    rw [hr]
    exact resource_eq_scope_evaluates_false hne

theorem cipher_slice_is_sound (req : Request) (entities : Entities) (ps : Policies) :
  IsSoundPolicySlice req entities (cipherSlice req.action req.resource ps) ps
:= by
  rw [is_sound_policy_slice_def_equiv]
  unfold IsSoundPolicySliceFalseDef
  apply And.intro
  case left =>
    intro p hp
    simp only [cipherSlice, List.mem_filter] at hp
    exact hp.left
  case right =>
    intro p hmem hnmem
    have hkeep : cipherKeeps req.action req.resource p = false := by
      cases hc : cipherKeeps req.action req.resource p with
      | false => rfl
      | true =>
        refine absurd ?_ hnmem
        simp only [cipherSlice, List.mem_filter]
        exact ⟨hmem, hc⟩
    exact dropped_policy_evaluates_false hkeep

theorem cipher_slice_sound : CipherSliceSound := by
  intro req entities ps
  exact isAuthorized_eq_for_sound_policy_slice req entities
    (cipherSlice req.action req.resource ps) ps (cipher_slice_is_sound req entities ps)

theorem cipher_slice_retains_exactly : CipherSliceRetainsExactly := by
  intro action resource ps p
  refine ⟨?_, ?_, ?_⟩
  · simp only [cipherSlice, List.mem_filter]
  · intro hmem hnot req entities haction hresource
    have hkeep : cipherKeeps req.action req.resource p = false := by
      rw [haction, hresource]
      cases hc : cipherKeeps action resource p with
      | false => rfl
      | true =>
        refine absurd ?_ hnot
        simp only [cipherSlice, List.mem_filter]
        exact ⟨hmem, hc⟩
    exact dropped_policy_evaluates_false hkeep
  · intro q ha hr
    simp only [cipherKeeps, ha, hr]

end CipherProof
