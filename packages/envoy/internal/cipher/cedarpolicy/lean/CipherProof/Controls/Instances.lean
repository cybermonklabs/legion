/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).
-/

module

public import CipherProof.Statements.Slice
import all Cedar.Data.Int64
import all Cedar.Data.List
import all Cedar.Data.Map
import all Cedar.Data.Set
import all Cedar.Spec.Authorizer
import all Cedar.Spec.Policy
import all Cedar.Spec.Response
import all Cedar.Spec.Value

@[expose] public section

namespace CipherProof.Controls

open Cedar.Data Cedar.Spec

/-
`isAuthorized`, `Set.make`, `Map.make` and `Int64.add?` are `public def` without
`@[expose]` in cedar-spec, so without `import all` their bodies do not reach this
module and nothing below rewrites or reduces at all.
-/
set_option maxHeartbeats 1000000
set_option maxRecDepth 10000

/-
`linter.unusedSimpArgs` is wrong about these goals, and acting on it cost a
build: it called `Pure.pure` unused in four `eval_*` proofs that were passing,
and removing it left all four with open goals. Its judgement is made on one
rewrite path, and dropping an argument changes the path.
-/
set_option linter.unusedSimpArgs false

/-! ## Fixtures -/

def tyUser : EntityType := { id := "User", path := [] }
def tyAction : EntityType := { id := "Action", path := [] }
def tyDoc : EntityType := { id := "Doc", path := [] }
def tyFolder : EntityType := { id := "Folder", path := [] }

def alice : EntityUID := { ty := tyUser, eid := "alice" }
def bob : EntityUID := { ty := tyUser, eid := "bob" }
def actRead : EntityUID := { ty := tyAction, eid := "read" }
def actWrite : EntityUID := { ty := tyAction, eid := "write" }
def grpRead : EntityUID := { ty := tyAction, eid := "readers" }
def docA : EntityUID := { ty := tyDoc, eid := "a" }
def docB : EntityUID := { ty := tyDoc, eid := "b" }
def folderPub : EntityUID := { ty := tyFolder, eid := "pub" }

def req : Request :=
  { principal := alice, action := actRead, resource := docA, context := Map.empty }

/--
The resource is under a folder and the action is in an action group, so a
membership scope over either one is satisfied without being an equality scope.
A store that lacked these ancestors would make the membership instances pass for
the wrong reason.

The two keys are written in `EntityUID` order — `Action::"read"` before
`Doc::"a"`, since `"Action" < "Doc"` — so the constructor gives a well-formed
map without `Map.make`'s `List.canonicalize`, whose ordering test does not
reduce here. Nothing below depends on well-formedness in any case:
`Entities.ancestorsOrEmpty` reads the store through the linear `Map.find?`.
-/
def entities : Entities :=
  Map.mk [
    (actRead, { attrs := Map.empty, ancestors := Set.mk [grpRead], tags := Map.empty }),
    (docA,    { attrs := Map.empty, ancestors := Set.mk [folderPub], tags := Map.empty })
  ]

/-- `9223372036854775807 + 1` leaves `Int64`, so the policy evaluates to an error
rather than to a boolean. -/
def overflow : Conditions :=
  [{ kind := .when,
     body := .binaryApp .add (.lit (.int 9223372036854775807)) (.lit (.int 1)) }]

def permitEq : Policy :=
  { id := "pEq", effect := .permit,
    principalScope := .principalScope .any,
    actionScope := .actionScope (.eq actRead),
    resourceScope := .resourceScope (.eq docA),
    condition := [] }

def forbidMem : Policy :=
  { id := "fMem", effect := .forbid,
    principalScope := .principalScope .any,
    actionScope := .actionScope (.eq actRead),
    resourceScope := .resourceScope (.mem folderPub),
    condition := [] }

def forbidIsMem : Policy :=
  { id := "fIsMem", effect := .forbid,
    principalScope := .principalScope .any,
    actionScope := .actionScope .any,
    resourceScope := .resourceScope (.isMem tyDoc folderPub),
    condition := [] }

def forbidActionIn : Policy :=
  { id := "fActIn", effect := .forbid,
    principalScope := .principalScope .any,
    actionScope := .actionInAny [grpRead],
    resourceScope := .resourceScope .any,
    condition := [] }

def errHit : Policy :=
  { id := "eHit", effect := .permit,
    principalScope := .principalScope .any,
    actionScope := .actionScope (.eq actRead),
    resourceScope := .resourceScope (.eq docA),
    condition := overflow }

def errMiss : Policy :=
  { id := "eMiss", effect := .permit,
    principalScope := .principalScope .any,
    actionScope := .actionScope (.eq actWrite),
    resourceScope := .resourceScope .any,
    condition := overflow }

def permitOther : Policy :=
  { id := "pOther", effect := .permit,
    principalScope := .principalScope .any,
    actionScope := .actionScope .any,
    resourceScope := .resourceScope (.eq docB),
    condition := [] }

/-- The request's principal is `alice`, so this policy can never be satisfied;
the filter keeps it all the same, because the view key holds no principal. -/
def permitBob : Policy :=
  { id := "pBob", effect := .permit,
    principalScope := .principalScope (.eq bob),
    actionScope := .actionScope (.eq actRead),
    resourceScope := .resourceScope (.eq docA),
    condition := [] }

/-- Satisfied by this request, and it names the principal, so a filter that
pruned on the principal scope would drop a rule that decides the request. -/
def permitAlice : Policy :=
  { id := "pAlice", effect := .permit,
    principalScope := .principalScope (.eq alice),
    actionScope := .actionScope (.eq actRead),
    resourceScope := .resourceScope (.eq docA),
    condition := [] }

def psAllow : Policies := [permitEq]
def psRefuseMem : Policies := [permitEq, forbidMem]
def psRefuseIsMem : Policies := [permitEq, forbidIsMem]
def psRefuseActionIn : Policies := [permitEq, forbidActionIn]
def psErrHit : Policies := [errHit]
def psErrMiss : Policies := [errMiss]
def psPermitThenErr : Policies := [permitEq, errHit]
def psIrrelevant : Policies := [permitEq, permitOther]
def psOtherPrincipal : Policies := [permitEq, permitBob]
def psOwnPrincipal : Policies := [permitAlice]

/-! ## How the `Response` theorems are discharged

`Cedar.Spec.evaluate` recurses over `Expr`, a nested inductive, so Lean compiles
it by well-founded recursion. Such a definition has no iota rule — not for
`decide`, not for `decide +kernel`, not for the kernel's own check — so an
`isAuthorized` instance over a nonempty rule list cannot be decided by
evaluation. Its equation lemmas do rewrite, which is the route
`CipherProof/Proof/Slice.lean` already takes, so these are rewritten instead.

A rewriting proof is not a weaker proof: `simp` discharges a goal by producing a
proof term, and the kernel checks that term against cedar-spec's definitions as
written. The `#print axioms` block at the foot of this file is the readout.

The policies themselves are kept folded. Each is reached through its own named
lemma — what it evaluates to, whether the filter keeps it, its id and its
effect — so that no `Response` goal has to carry nine unfolded policies.
-/

attribute [local simp]
  Policy.toExpr PrincipalScope.toExpr ActionScope.toExpr ResourceScope.toExpr Scope.toExpr
  Conditions.toExpr Condition.toExpr Var.eqEntityUID Var.inEntityUID Var.isEntityType

attribute [local simp]
  evaluate apply₁ apply₂ inₑ inₛ intOrErr Entities.ancestorsOrEmpty

attribute [local simp]
  Result.as Value.asBool Value.asEntityUID Except.map Except.bind Except.pure

attribute [local simp]
  isAuthorized satisfied satisfiedWithEffect satisfiedPolicies hasError errored errorPolicies

attribute [local simp]
  Set.make Set.isEmpty Set.empty Set.contains Set.any Set.mapOrErr Set.toList
  List.canonicalize List.insertCanonical List.mapM₁
  Map.find? Map.toList

attribute [local simp]
  cipherSlice

/-
`req` and `entities` are kept out of this set on purpose. A `Response` goal has
to keep them folded, or the left-hand sides of `eval_*` and `keeps_*` no longer
match what the goal has been rewritten to, which is what left
`slice_permitThenErr` with a goal in build 7.
-/
attribute [local simp]
  psAllow psRefuseMem psRefuseIsMem psRefuseActionIn psErrHit psErrMiss psPermitThenErr
  psIrrelevant psOtherPrincipal psOwnPrincipal

/-- `Int64.ofInt?` is not exposed by cedar-spec, so `simp` cannot see the
overflow without this; `decide` can, because `ofInt?` is not recursive. -/
@[local simp] theorem add_overflow : Int64.add? 9223372036854775807 1 = none := by decide

/-! ## Reduction controls

These say which procedures reduce, so that a `decide` elsewhere in the file is
evidence rather than a hope. `String` `<` is not among them, which is why the
entity store avoids `Map.make` and why every set the authorizer builds here is
empty or a singleton.
-/

example : ((Value.prim (.bool true)) == (Value.prim (.bool true))) = true := by decide
example : List.canonicalize (fun x => x) ([] : List PolicyID) = [] := by decide
example : List.insertCanonical (fun x => x) "a" ([] : List PolicyID) = ["a"] := by decide
example : List.canonicalize (fun x => x) (["a"] : List PolicyID) = ["a"] := by decide
example : (Set.make ([] : List PolicyID)).isEmpty = true := by decide
example : (Set.make (["a"] : List PolicyID)).isEmpty = false := by decide

/-! ## Non-vacuity

An instance over an empty request or an empty rule set passes for reasons that
have nothing to do with the filter.
-/

theorem nonvacuous_request :
  req.principal.eid ≠ "" ∧ req.action.eid ≠ "" ∧ req.resource.eid ≠ "" := by decide

theorem nonvacuous_store : entities.toList ≠ [] := by decide

theorem nonvacuous_lists :
  psAllow ≠ [] ∧ psRefuseMem ≠ [] ∧ psRefuseIsMem ≠ [] ∧ psRefuseActionIn ≠ [] ∧
  psErrHit ≠ [] ∧ psErrMiss ≠ [] ∧ psPermitThenErr ≠ [] ∧ psIrrelevant ≠ [] ∧
  psOtherPrincipal ≠ [] ∧ psOwnPrincipal ≠ []
:= by decide

/-! ## Identity of each rule

`satisfiedWithEffect` and `errored` read only these two fields, so giving them
as lemmas keeps the policies folded in every `Response` goal.
-/

@[local simp] theorem permitEq_id : permitEq.id = "pEq" := rfl
@[local simp] theorem permitAlice_id : permitAlice.id = "pAlice" := rfl
@[local simp] theorem permitBob_id : permitBob.id = "pBob" := rfl
@[local simp] theorem permitOther_id : permitOther.id = "pOther" := rfl
@[local simp] theorem forbidMem_id : forbidMem.id = "fMem" := rfl
@[local simp] theorem forbidIsMem_id : forbidIsMem.id = "fIsMem" := rfl
@[local simp] theorem forbidActionIn_id : forbidActionIn.id = "fActIn" := rfl
@[local simp] theorem errHit_id : errHit.id = "eHit" := rfl
@[local simp] theorem errMiss_id : errMiss.id = "eMiss" := rfl

@[local simp] theorem permitEq_effect : permitEq.effect = Effect.permit := rfl
@[local simp] theorem permitAlice_effect : permitAlice.effect = Effect.permit := rfl
@[local simp] theorem permitBob_effect : permitBob.effect = Effect.permit := rfl
@[local simp] theorem permitOther_effect : permitOther.effect = Effect.permit := rfl
@[local simp] theorem forbidMem_effect : forbidMem.effect = Effect.forbid := rfl
@[local simp] theorem forbidIsMem_effect : forbidIsMem.effect = Effect.forbid := rfl
@[local simp] theorem forbidActionIn_effect : forbidActionIn.effect = Effect.forbid := rfl
@[local simp] theorem errHit_effect : errHit.effect = Effect.permit := rfl
@[local simp] theorem errMiss_effect : errMiss.effect = Effect.permit := rfl

/-! ## What each rule evaluates to

Stated separately so a failure names the rule rather than the authorizer. These
are the only places the fixtures and the policies are unfolded; every goal below
keeps them folded and goes through these.
-/

theorem eval_permitEq : evaluate permitEq.toExpr req entities = .ok true := by
  simp [permitEq, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

theorem eval_permitAlice : evaluate permitAlice.toExpr req entities = .ok true := by
  simp [permitAlice, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

theorem eval_permitBob : evaluate permitBob.toExpr req entities = .ok false := by
  simp [permitBob, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

theorem eval_permitOther : evaluate permitOther.toExpr req entities = .ok false := by
  simp [permitOther, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

/-
The three membership scopes end in list membership on `(Set.mk [...]).elts`, which
`simp` leaves as an `ite` on its `Decidable` instance. The closing `decide` is on
that residue alone and reaches no `evaluate`.
-/
theorem eval_forbidMem : evaluate forbidMem.toExpr req entities = .ok true := by
  simp [forbidMem, req, entities, tyUser, tyAction, tyDoc, tyFolder,
    alice, actRead, grpRead, docA, folderPub, Coe.coe, Bind.bind, Functor.map,
    Set.contains, List.mem_singleton, List.mem_cons, decide_eq_true_eq]
  all_goals decide

theorem eval_forbidIsMem : evaluate forbidIsMem.toExpr req entities = .ok true := by
  simp [forbidIsMem, req, entities, tyUser, tyAction, tyDoc, tyFolder,
    alice, actRead, grpRead, docA, folderPub, Coe.coe, Bind.bind, Functor.map,
    Set.contains, List.mem_singleton, List.mem_cons, decide_eq_true_eq]
  all_goals decide

theorem eval_forbidActionIn : evaluate forbidActionIn.toExpr req entities = .ok true := by
  simp [forbidActionIn, req, entities, tyUser, tyAction, tyDoc, tyFolder,
    alice, actRead, grpRead, docA, folderPub, Coe.coe, Bind.bind, Functor.map,
    Set.contains, List.mem_singleton, List.mem_cons, decide_eq_true_eq]
  all_goals decide

/-- The overflow is reached, because every scope ahead of it is true. -/
theorem eval_errHit : evaluate errHit.toExpr req entities = .error Error.arithBoundsError := by
  simp [errHit, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

/-- The overflow is **not** reached: the action scope is false and `.and`
short-circuits ahead of the condition. -/
theorem eval_errMiss : evaluate errMiss.toExpr req entities = .ok false := by
  simp [errMiss, req, entities, overflow, tyUser, tyAction, tyDoc, tyFolder,
    alice, bob, actRead, actWrite, grpRead, docA, docB, folderPub,
    Coe.coe, Bind.bind, Functor.map, Pure.pure]

attribute [local simp]
  eval_permitEq eval_permitAlice eval_permitBob eval_permitOther
  eval_forbidMem eval_forbidIsMem eval_forbidActionIn eval_errHit eval_errMiss

/-! ## Whether each rule is satisfied, and whether it errors

`satisfied` and `hasError` are the last places a `Response` goal can reach
`evaluate`. Stating them per policy keeps them out of the `Response` proofs,
which must open the rule list before anything dives under the binder of
`List.filterMap`.
-/

theorem satisfied_permitEq : satisfied permitEq req entities = true := by
  simp only [satisfied, eval_permitEq]
  all_goals decide

theorem hasError_permitEq : hasError permitEq req entities = false := by
  simp only [hasError, eval_permitEq]
  all_goals decide

theorem satisfied_permitAlice : satisfied permitAlice req entities = true := by
  simp only [satisfied, eval_permitAlice]
  all_goals decide

theorem hasError_permitAlice : hasError permitAlice req entities = false := by
  simp only [hasError, eval_permitAlice]
  all_goals decide

theorem satisfied_permitBob : satisfied permitBob req entities = false := by
  simp only [satisfied, eval_permitBob]
  all_goals decide

theorem hasError_permitBob : hasError permitBob req entities = false := by
  simp only [hasError, eval_permitBob]
  all_goals decide

theorem satisfied_permitOther : satisfied permitOther req entities = false := by
  simp only [satisfied, eval_permitOther]
  all_goals decide

theorem hasError_permitOther : hasError permitOther req entities = false := by
  simp only [hasError, eval_permitOther]
  all_goals decide

theorem satisfied_forbidMem : satisfied forbidMem req entities = true := by
  simp only [satisfied, eval_forbidMem]
  all_goals decide

theorem hasError_forbidMem : hasError forbidMem req entities = false := by
  simp only [hasError, eval_forbidMem]
  all_goals decide

theorem satisfied_forbidIsMem : satisfied forbidIsMem req entities = true := by
  simp only [satisfied, eval_forbidIsMem]
  all_goals decide

theorem hasError_forbidIsMem : hasError forbidIsMem req entities = false := by
  simp only [hasError, eval_forbidIsMem]
  all_goals decide

theorem satisfied_forbidActionIn : satisfied forbidActionIn req entities = true := by
  simp only [satisfied, eval_forbidActionIn]
  all_goals decide

theorem hasError_forbidActionIn : hasError forbidActionIn req entities = false := by
  simp only [hasError, eval_forbidActionIn]
  all_goals decide

theorem satisfied_errHit : satisfied errHit req entities = false := by
  simp only [satisfied, eval_errHit]
  all_goals decide

theorem hasError_errHit : hasError errHit req entities = true := by
  simp only [hasError, eval_errHit]
  all_goals decide

theorem satisfied_errMiss : satisfied errMiss req entities = false := by
  simp only [satisfied, eval_errMiss]
  all_goals decide

theorem hasError_errMiss : hasError errMiss req entities = false := by
  simp only [hasError, eval_errMiss]
  all_goals decide

/-! ## Which rules the filter keeps

Each `Response` below is insensitive to a filter that keeps a rule the request
can never satisfy, so these per-rule equations are what separates the intended
filter from one that prunes on the wrong scope. They are decided, not rewritten:
`cipherKeeps` reduces.
-/

@[local simp] theorem keeps_permitEq :
  cipherKeeps req.action req.resource permitEq = true := by decide
@[local simp] theorem keeps_permitAlice :
  cipherKeeps req.action req.resource permitAlice = true := by decide
@[local simp] theorem keeps_permitBob :
  cipherKeeps req.action req.resource permitBob = true := by decide
@[local simp] theorem keeps_forbidMem :
  cipherKeeps req.action req.resource forbidMem = true := by decide
@[local simp] theorem keeps_forbidIsMem :
  cipherKeeps req.action req.resource forbidIsMem = true := by decide
@[local simp] theorem keeps_forbidActionIn :
  cipherKeeps req.action req.resource forbidActionIn = true := by decide
@[local simp] theorem keeps_errHit :
  cipherKeeps req.action req.resource errHit = true := by decide
@[local simp] theorem keeps_errMiss :
  cipherKeeps req.action req.resource errMiss = false := by decide
@[local simp] theorem keeps_permitOther :
  cipherKeeps req.action req.resource permitOther = false := by decide

/-! ## A reachable allow

Both scopes of the kept rule are equality scopes naming the request's own action
and resource, which is the only shape the filter is allowed to prune on.
-/

theorem slice_allow : cipherSlice req.action req.resource psAllow = [permitEq] := by decide

/-
`simp only`, not `simp`: the local simp set holds `satisfied`, `evaluate` and
`Policy.toExpr`, and with the rule list still folded those unfold under the
binder of `List.filterMap`, where the bound variable leaves `eval_permitEq`
nothing to match. This list opens the list first and never names them. What is
left afterwards carries no well-founded definition, so `decide` can finish it.
-/
theorem allow_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psAllow) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psAllow, cipherSlice, List.filter_cons, List.filter_nil, keeps_permitEq,
    ite_true, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect]
  decide

theorem allow_full :
  isAuthorized req entities psAllow =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psAllow, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect]
  decide

/-! ## A refusal on the same rules, through a membership scope

`resource in Folder::"pub"` is satisfied by a resource other than the named one,
so a filter that read it as an equality bound would drop the forbid and turn this
denial into the allow above.
-/

theorem slice_refuseMem :
  cipherSlice req.action req.resource psRefuseMem = psRefuseMem := by decide

theorem refuseMem_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseMem) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fMem"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseMem, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_forbidMem, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidMem, hasError_forbidMem, forbidMem_id, forbidMem_effect]
  decide

theorem refuseMem_full :
  isAuthorized req entities psRefuseMem =
    { decision := .deny,
      determiningPolicies := Set.mk ["fMem"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseMem, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidMem, hasError_forbidMem, forbidMem_id, forbidMem_effect]
  decide

/-! ## A refusal through an is-in scope

`resource is Doc in Folder::"pub"` carries an entity too, and it is no more an
equality bound than the plain membership scope is.
-/

theorem slice_refuseIsMem :
  cipherSlice req.action req.resource psRefuseIsMem = psRefuseIsMem := by decide

theorem refuseIsMem_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseIsMem) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fIsMem"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseIsMem, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_forbidIsMem, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidIsMem, hasError_forbidIsMem, forbidIsMem_id, forbidIsMem_effect]
  decide

theorem refuseIsMem_full :
  isAuthorized req entities psRefuseIsMem =
    { decision := .deny,
      determiningPolicies := Set.mk ["fIsMem"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseIsMem, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidIsMem, hasError_forbidIsMem, forbidIsMem_id, forbidIsMem_effect]
  decide

/-! ## A refusal through an action group

`action in [Action::"readers"]` is satisfied by `Action::"read"` through the
entity store, and the group is not the action, so a single-element action set is
not an equality bound either.
-/

theorem slice_refuseActionIn :
  cipherSlice req.action req.resource psRefuseActionIn = psRefuseActionIn := by decide

theorem refuseActionIn_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseActionIn) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fActIn"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseActionIn, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_forbidActionIn, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidActionIn, hasError_forbidActionIn, forbidActionIn_id, forbidActionIn_effect]
  decide

theorem refuseActionIn_full :
  isAuthorized req entities psRefuseActionIn =
    { decision := .deny,
      determiningPolicies := Set.mk ["fActIn"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psRefuseActionIn, isAuthorized, satisfiedPolicies, errorPolicies,
    satisfiedWithEffect, errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_forbidActionIn, hasError_forbidActionIn, forbidActionIn_id, forbidActionIn_effect]
  decide

/-! ## A matching rule that errors

The diagnostic has to survive the filter, which is a third observable beside the
decision and the determining ids.
-/

theorem errHit_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psErrHit) =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk ["eHit"] }
:= by
  simp only [psErrHit, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_errHit, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_errHit, hasError_errHit, errHit_id, errHit_effect]
  decide

theorem errHit_full :
  isAuthorized req entities psErrHit =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk ["eHit"] }
:= by
  simp only [psErrHit, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_errHit, hasError_errHit, errHit_id, errHit_effect]
  decide

/-! ## An unmatched rule that errors

The same condition on a rule naming another action reports nothing on either
side, which is what `eval_errMiss` says. Dropping such a rule therefore loses no
diagnostic.
-/

theorem slice_errMiss : cipherSlice req.action req.resource psErrMiss = [] := by decide

theorem errMiss_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psErrMiss) =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psErrMiss, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_errMiss, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_errMiss, hasError_errMiss, errMiss_id, errMiss_effect]
  decide

theorem errMiss_full :
  isAuthorized req entities psErrMiss =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psErrMiss, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_errMiss, hasError_errMiss, errMiss_id, errMiss_effect]
  decide

/-! ## An earlier permit does not hide an error

The allow and the erroring id are carried by the same `Response`, so a rule that
errors stays visible behind a rule that succeeds.
-/

/-- Not `decide`: deciding this would compare the two lists through
`Cedar.Spec.decExpr`, which is mutually recursive over `Expr` and does not
reduce. Not `rfl` either — `cipherSlice` is a `public def` that a theorem
exported from this module may not unfold. `List.filter` over the two `keeps_*`
lemmas settles it by rewriting. -/
theorem slice_permitThenErr :
  cipherSlice req.action req.resource psPermitThenErr = psPermitThenErr := by simp

theorem permitThenErr_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psPermitThenErr) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk ["eHit"] }
:= by
  simp only [psPermitThenErr, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_errHit, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_errHit, hasError_errHit, errHit_id, errHit_effect]
  decide

theorem permitThenErr_full :
  isAuthorized req entities psPermitThenErr =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk ["eHit"] }
:= by
  simp only [psPermitThenErr, isAuthorized, satisfiedPolicies, errorPolicies,
    satisfiedWithEffect, errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_errHit, hasError_errHit, errHit_id, errHit_effect]
  decide

/-! ## An irrelevant rule causes no error

A rule the filter drops contributes to none of the three `Response` fields,
rather than merely not changing the decision.
-/

theorem slice_irrelevant :
  cipherSlice req.action req.resource psIrrelevant = [permitEq] := by decide

theorem irrelevant_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psIrrelevant) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psIrrelevant, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_permitOther, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_permitOther, hasError_permitOther, permitOther_id, permitOther_effect]
  decide

theorem irrelevant_full :
  isAuthorized req entities psIrrelevant =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psIrrelevant, isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect,
    errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_permitOther, hasError_permitOther, permitOther_id, permitOther_effect]
  decide

/-! ## The principal scope is not consulted

`permitBob` can never be satisfied, so no `Response` can see whether the filter
drops it. The slice itself can, and the shipped `compile` keys its view on the
action and the resource alone.
-/

theorem slice_otherPrincipal :
  cipherSlice req.action req.resource psOtherPrincipal = psOtherPrincipal := by decide

theorem otherPrincipal_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psOtherPrincipal) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psOtherPrincipal, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitEq, keeps_permitBob, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_permitBob, hasError_permitBob, permitBob_id, permitBob_effect]
  decide

theorem otherPrincipal_full :
  isAuthorized req entities psOtherPrincipal =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psOtherPrincipal, isAuthorized, satisfiedPolicies, errorPolicies,
    satisfiedWithEffect, errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitEq, hasError_permitEq, permitEq_id, permitEq_effect,
    satisfied_permitBob, hasError_permitBob, permitBob_id, permitBob_effect]
  decide

/-! ## A rule that names the principal still decides the request

`permitAlice` is the allow this request turns on, and its principal scope is an
equality scope. A filter that consulted that scope would deny a request Cedar
allows, which is the observable the section above cannot show.
-/

theorem slice_ownPrincipal :
  cipherSlice req.action req.resource psOwnPrincipal = [permitAlice] := by decide

theorem ownPrincipal_slice :
  isAuthorized req entities (cipherSlice req.action req.resource psOwnPrincipal) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pAlice"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psOwnPrincipal, cipherSlice, List.filter_cons, List.filter_nil,
    keeps_permitAlice, ite_true, ite_false, reduceIte,
    isAuthorized, satisfiedPolicies, errorPolicies, satisfiedWithEffect, errored,
    List.filterMap_cons, List.filterMap_nil,
    satisfied_permitAlice, hasError_permitAlice, permitAlice_id, permitAlice_effect]
  decide

theorem ownPrincipal_full :
  isAuthorized req entities psOwnPrincipal =
    { decision := .allow,
      determiningPolicies := Set.mk ["pAlice"],
      erroringPolicies := Set.mk [] }
:= by
  simp only [psOwnPrincipal, isAuthorized, satisfiedPolicies, errorPolicies,
    satisfiedWithEffect, errored, List.filterMap_cons, List.filterMap_nil,
    satisfied_permitAlice, hasError_permitAlice, permitAlice_id, permitAlice_effect]
  decide

/-! ## Axiom readout

A rewritten proof is only as good as what it rests on. Anything beyond
`propext`, `Classical.choice` and `Quot.sound` shows here and in no other output
of the build.
-/

#print axioms allow_slice
#print axioms allow_full
#print axioms refuseMem_slice
#print axioms refuseMem_full
#print axioms refuseIsMem_slice
#print axioms refuseIsMem_full
#print axioms refuseActionIn_slice
#print axioms refuseActionIn_full
#print axioms errHit_slice
#print axioms errHit_full
#print axioms errMiss_slice
#print axioms errMiss_full
#print axioms permitThenErr_slice
#print axioms permitThenErr_full
#print axioms irrelevant_slice
#print axioms irrelevant_full
#print axioms otherPrincipal_slice
#print axioms otherPrincipal_full
#print axioms ownPrincipal_slice
#print axioms ownPrincipal_full

end CipherProof.Controls
