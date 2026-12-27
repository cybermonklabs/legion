/-
`policyBodyExpr` (`Proof/PolicyBody.lean`) is quoted from the translated text. This file fails to build unless
it is the body of the policy loop inside the translated `compile`.

It looks through the definition of `compile.impl` for a term equal to the quoted loop, with the captured
locals as the variables of the Go. The loop must stand there once. The four altered copies must not be found:
the policy stored among the views, the row and the revision exchanged, the limits and `rememberGroup`
exchanged, and two of the cells that only the early returns write exchanged.
-/
module

public import CipherProof.Proof.PolicyBody
public meta import Lean

@[expose] public section

noncomputable section

namespace CipherProof.Controls
open Perennial Perennial.CipherBridge
variable [GooseExts] [GoGlobalContext]

/-- A loop over the policy rows with the given body. -/
def policyLoopOver (body : Expr) : Expr :=
  App (App (Val (slice.forRange
      github_com.sjawhar.envoy.«internal».cipher.policyrev.PolicyRow.ty)) (Var "$range"))
    (Lam "$key" body)

def policyLoopInCompile : Expr :=
  policyLoopOver (policyBodyExpr (Var "c") (Var "row") (Var "revision") (Var "limits")
    (Var "rememberGroup") (Var "$res0") (Var "$res1") (Var "$res2"))

def policyLoopWrongStore : Expr :=
  policyLoopOver (policyBodyWrongMap (Var "c") (Var "row") (Var "revision") (Var "limits")
    (Var "rememberGroup") (Var "$res0") (Var "$res1") (Var "$res2"))

def policyLoopWrongCell : Expr :=
  policyLoopOver (policyBodyExpr (Var "c") (Var "revision") (Var "row") (Var "limits")
    (Var "rememberGroup") (Var "$res0") (Var "$res1") (Var "$res2"))

def policyLoopWrongLimits : Expr :=
  policyLoopOver (policyBodyExpr (Var "c") (Var "row") (Var "revision") (Var "rememberGroup")
    (Var "limits") (Var "$res0") (Var "$res1") (Var "$res2"))

def policyLoopWrongResult : Expr :=
  policyLoopOver (policyBodyExpr (Var "c") (Var "row") (Var "revision") (Var "limits")
    (Var "rememberGroup") (Var "$res0") (Var "$res2") (Var "$res1"))

end CipherProof.Controls

open Lean Meta Elab in
run_cmd Command.liftTermElabM do
  let impl := ``Perennial.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile.impl
  let some (.defnInfo d) := (← getEnv).find? impl | throwError "UNKNOWN: no definition {impl}"
  lambdaTelescope d.value fun xs body => do
    let body ← instantiateMVars body
    let quoted : List Name := [``CipherProof.Controls.policyLoopOver,
      ``Perennial.CipherBridge.policyBodyExpr,
      ``Perennial.CipherBridge.policyBodyWrongMap, ``Perennial.CipherBridge.policyBodyExprOf]
    let mut verdicts : Array Nat := #[]
    for name in [``CipherProof.Controls.policyLoopInCompile,
        ``CipherProof.Controls.policyLoopWrongStore, ``CipherProof.Controls.policyLoopWrongCell,
        ``CipherProof.Controls.policyLoopWrongLimits, ``CipherProof.Controls.policyLoopWrongResult] do
      let some (.defnInfo l) := (← getEnv).find? name | throwError "UNKNOWN: no {name}"
      let want ← instantiateValueLevelParams (.defnInfo l) []
      let want := (want.beta xs).headBeta
      let want ← deltaExpand want (quoted.contains ·)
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
          else if (e.find? fun s => s.isAppOf ``Perennial.slice.forRange).isSome then
            if ← withReducible <| isDefEq e want then hits := hits + 1
        for c in e.getAppArgs do todo := todo.push c
        if e.isLambda || e.isLet then todo := todo.push e.bindingBody!
      if seen == 0 then throwError "UNKNOWN: nothing was compared with {name}"
      verdicts := verdicts.push hits
    unless verdicts == #[1, 0, 0, 0, 0] do
      throwError "policyBodyExpr is not the policy loop's body, or an altered copy was found: {verdicts}"
