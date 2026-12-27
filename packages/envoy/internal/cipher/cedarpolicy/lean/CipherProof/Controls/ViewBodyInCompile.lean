/-
`viewBodyExpr` (`Proof/Body.lean`) is written out by hand. This file fails to build unless it is the
body of the view loop inside the translated `compile`.

It looks through the definition of `compile.impl` for a term equal to the quoted loop, with the
captured locals as the variables of the Go. The loop must stand there once. The two altered copies
must not be found.
-/
module

public import CipherProof.Proof.Body
public meta import Lean

@[expose] public section

noncomputable section

namespace CipherProof.Controls
open Perennial Perennial.CipherBridge
variable [GooseExts] [GoGlobalContext]

/-- The loop as it must stand in `compile`. -/
def viewLoopInCompile : Expr :=
  App (App (Val (map.forRange
      github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty
      github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Var "$range"))
    (Lam "$key" (viewBodyExpr (Var "view") (Var "key") (Var "p") (Var "id")))

/-- Control: the same loop inserting into the key's cell. -/
def viewLoopWrongCell : Expr :=
  App (App (Val (map.forRange
      github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty
      github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Var "$range"))
    (Lam "$key" (viewBodyExpr (Var "key") (Var "view") (Var "p") (Var "id")))

/-- Control: the same loop over another policy. -/
def viewLoopWrongPolicy : Expr :=
  App (App (Val (map.forRange
      github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty
      github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Var "$range"))
    (Lam "$key" (viewBodyExpr (Var "view") (Var "key") (Var "q") (Var "id")))

end CipherProof.Controls

open Lean Meta Elab in
run_cmd Command.liftTermElabM do
  let impl := ``Perennial.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile.impl
  let some (.defnInfo d) := (← getEnv).find? impl | throwError "UNKNOWN: no definition {impl}"
  lambdaTelescope d.value fun xs body => do
    let body ← instantiateMVars body
    let mut verdicts : Array Nat := #[]
    for name in [``CipherProof.Controls.viewLoopInCompile, ``CipherProof.Controls.viewLoopWrongCell,
        ``CipherProof.Controls.viewLoopWrongPolicy] do
      let some (.defnInfo l) := (← getEnv).find? name | throwError "UNKNOWN: no {name}"
      let want ← instantiateValueLevelParams (.defnInfo l) []
      let want := (want.beta xs).headBeta
      let want ← deltaExpand want (· == ``Perennial.CipherBridge.viewBodyExpr)
      let want ← Core.betaReduce want
      let mut seen : Nat := 0
      let mut hits : Nat := 0
      let head := want.getAppFn
      let mut todo := #[body]
      while !todo.isEmpty do
        let e := todo.back!
        todo := todo.pop
        if e.getAppFn == head && e.getAppNumArgs == want.getAppNumArgs then
          seen := seen + 1
          if e == want then hits := hits + 1
          else if (e.find? fun s => s.isAppOf ``Perennial.map.insert).isSome then
            if ← withReducible <| isDefEq e want then hits := hits + 1
        for c in e.getAppArgs do todo := todo.push c
        if e.isLambda || e.isLet then todo := todo.push e.bindingBody!
      if seen == 0 then throwError "UNKNOWN: nothing was compared with {name}"
      verdicts := verdicts.push hits
    unless verdicts == #[1, 0, 0] do
      throwError "viewBodyExpr is not the view loop's body, or an altered copy was found: {verdicts}"
