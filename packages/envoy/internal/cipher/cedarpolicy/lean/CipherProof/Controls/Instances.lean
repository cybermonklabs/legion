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
module and nothing below reduces. Evaluating the authorizer in the kernel costs
more than a proof script of the same length, hence the raised budgets.
-/
set_option maxHeartbeats 1000000
set_option maxRecDepth 10000

/-! ## Reduction controls

A `decide` is evidence only if the procedure it names reduces. Each example here
isolates one reduction that every instance below depends on, so a failure names
its own cause instead of implicating the whole authorizer.
-/

-- Equality of values drives `satisfied` and `apply₂ .eq`; it is the one
-- procedure here defined by mutual recursion over a nested inductive.
example : ((Value.prim (.bool true)) == (Value.prim (.bool true))) = true := by decide

-- `Set.make` orders policy ids by `String`, so every `Response` field below is a
-- canonicalisation result, not the list as written.
example : (Set.make ["b", "a"] : Set PolicyID) = Set.mk ["a", "b"] := by decide

-- The erroring instances rest on this and on nothing else about `Int64`.
example : Int64.add? 9223372036854775807 1 = none := by decide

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
-/
def entities : Entities :=
  Map.make [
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

/-! ## Non-vacuity

An instance over an empty request or an empty rule set passes for reasons that
have nothing to do with the filter.
-/

example : req.principal.eid ≠ "" ∧ req.action.eid ≠ "" ∧ req.resource.eid ≠ "" := by decide

example : entities.toList ≠ [] := by decide

example :
  psAllow ≠ [] ∧ psRefuseMem ≠ [] ∧ psRefuseIsMem ≠ [] ∧ psRefuseActionIn ≠ [] ∧
  psErrHit ≠ [] ∧ psErrMiss ≠ [] ∧ psPermitThenErr ≠ [] ∧ psIrrelevant ≠ [] ∧
  psOtherPrincipal ≠ [] ∧ psOwnPrincipal ≠ []
:= by decide

/-! ## Which rules the filter keeps

Each `Response` below is insensitive to a filter that keeps a rule the request
can never satisfy, so these per-rule equations are what separates the intended
filter from one that prunes on the wrong scope.
-/

example : cipherKeeps req.action req.resource permitEq = true := by decide
example : cipherKeeps req.action req.resource forbidMem = true := by decide
example : cipherKeeps req.action req.resource forbidIsMem = true := by decide
example : cipherKeeps req.action req.resource forbidActionIn = true := by decide
example : cipherKeeps req.action req.resource errHit = true := by decide
example : cipherKeeps req.action req.resource permitBob = true := by decide
example : cipherKeeps req.action req.resource permitAlice = true := by decide
example : cipherKeeps req.action req.resource errMiss = false := by decide
example : cipherKeeps req.action req.resource permitOther = false := by decide

/-! ## A reachable allow

Both scopes of the kept rule are equality scopes naming the request's own action
and resource, which is the only shape the filter is allowed to prune on.
-/

example : cipherSlice req.action req.resource psAllow = [permitEq] := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psAllow) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psAllow =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## A refusal on the same rules, through a membership scope

`resource in Folder::"pub"` is satisfied by a resource other than the named one,
so a filter that read it as an equality bound would drop the forbid and turn this
denial into the allow above.
-/

example : cipherSlice req.action req.resource psRefuseMem = psRefuseMem := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseMem) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fMem"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psRefuseMem =
    { decision := .deny,
      determiningPolicies := Set.mk ["fMem"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## A refusal through an is-in scope

`resource is Doc in Folder::"pub"` carries an entity too, and it is no more an
equality bound than the plain membership scope is.
-/

example : cipherSlice req.action req.resource psRefuseIsMem = psRefuseIsMem := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseIsMem) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fIsMem"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psRefuseIsMem =
    { decision := .deny,
      determiningPolicies := Set.mk ["fIsMem"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## A refusal through an action group

`action in [Action::"readers"]` is satisfied by `Action::"read"` through the
entity store, and the group is not the action, so a single-element action set is
not an equality bound either.
-/

example : cipherSlice req.action req.resource psRefuseActionIn = psRefuseActionIn := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psRefuseActionIn) =
    { decision := .deny,
      determiningPolicies := Set.mk ["fActIn"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psRefuseActionIn =
    { decision := .deny,
      determiningPolicies := Set.mk ["fActIn"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## A matching rule that errors

The diagnostic has to survive the filter, which is a third observable beside the
decision and the determining ids.
-/

example :
  isAuthorized req entities (cipherSlice req.action req.resource psErrHit) =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk ["eHit"] }
:= by decide

example :
  isAuthorized req entities psErrHit =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk ["eHit"] }
:= by decide

/-! ## An unmatched rule that errors

The same condition on a rule naming another action reports nothing on either
side: `Policy.toExpr` conjoins the scopes ahead of the condition, and `.and`
short-circuits on the false action scope before the overflow is reached. Dropping
such a rule therefore loses no diagnostic.
-/

example : cipherSlice req.action req.resource psErrMiss = [] := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psErrMiss) =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psErrMiss =
    { decision := .deny,
      determiningPolicies := Set.mk [],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## An earlier permit does not hide an error

The allow and the erroring id are carried by the same `Response`, so a rule that
errors stays visible behind a rule that succeeds.
-/

example : cipherSlice req.action req.resource psPermitThenErr = psPermitThenErr := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psPermitThenErr) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk ["eHit"] }
:= by decide

example :
  isAuthorized req entities psPermitThenErr =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk ["eHit"] }
:= by decide

/-! ## An irrelevant rule causes no error

A rule the filter drops contributes to none of the three `Response` fields,
rather than merely not changing the decision.
-/

example : cipherSlice req.action req.resource psIrrelevant = [permitEq] := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psIrrelevant) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psIrrelevant =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## The principal scope is not consulted

`permitBob` can never be satisfied, so no `Response` can see whether the filter
drops it. The slice itself can, and the shipped `compile` keys its view on the
action and the resource alone.
-/

example : cipherSlice req.action req.resource psOtherPrincipal = psOtherPrincipal := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psOtherPrincipal) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psOtherPrincipal =
    { decision := .allow,
      determiningPolicies := Set.mk ["pEq"],
      erroringPolicies := Set.mk [] }
:= by decide

/-! ## A rule that names the principal still decides the request

`permitAlice` is the allow this request turns on, and its principal scope is an
equality scope. A filter that consulted that scope would deny a request Cedar
allows, which is the observable the section above cannot show.
-/

example : cipherSlice req.action req.resource psOwnPrincipal = [permitAlice] := by decide

example :
  isAuthorized req entities (cipherSlice req.action req.resource psOwnPrincipal) =
    { decision := .allow,
      determiningPolicies := Set.mk ["pAlice"],
      erroringPolicies := Set.mk [] }
:= by decide

example :
  isAuthorized req entities psOwnPrincipal =
    { decision := .allow,
      determiningPolicies := Set.mk ["pAlice"],
      erroringPolicies := Set.mk [] }
:= by decide

end CipherProof.Controls
