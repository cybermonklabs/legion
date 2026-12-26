/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).
-/

module

public import Cedar.Spec

@[expose] public section

namespace Cedar.Spec

/--
The entity an equality scope names, and nothing else.

Upstream's `Scope.bound` is a different function: it answers `some` for `mem`
and `isMem` too. Those are membership tests, which an entity other than the
named one can satisfy, so they are no grounds for dropping a policy.
-/
def Scope.eqBound : Scope → Option EntityUID
  | .eq uid    => some uid
  | .any       => none
  | .mem _     => none
  | .is _      => none
  | .isMem _ _ => none

end Cedar.Spec

namespace CipherProof

open Cedar.Spec

/--
`actionInAny` is the scope of `action in [...]`, which more than one action
satisfies, so it names no single entity.
-/
def actionEqBound : ActionScope → Option EntityUID
  | .actionScope s => s.eqBound
  | .actionInAny _ => none

def resourceEqBound : ResourceScope → Option EntityUID
  | .resourceScope s => s.eqBound

/--
`scopeCanMatch` of `snapshot.go`, whose body is `!exact || equal.Entity == entity`.
-/
def canMatch : Option EntityUID → EntityUID → Bool
  | some bound, uid => bound == uid
  | none,       _   => true

/--
The test `compile` applies to each policy before it enters the resource view for
the key `(action, resource)`. The principal scope is not consulted.
-/
def cipherKeeps (action resource : EntityUID) (p : Policy) : Bool :=
  canMatch (actionEqBound p.actionScope) action &&
  canMatch (resourceEqBound p.resourceScope) resource

def cipherSlice (action resource : EntityUID) (ps : Policies) : Policies :=
  ps.filter (cipherKeeps action resource)

/--
One `Response` equality carries the decision, the determining policy ids and the
erroring policy ids together, which are the three results the subset has to
agree on with the full set.
-/
def CipherSliceSound : Prop :=
  ∀ (req : Request) (entities : Entities) (ps : Policies),
    isAuthorized req entities (cipherSlice req.action req.resource ps) =
      isAuthorized req entities ps

end CipherProof
