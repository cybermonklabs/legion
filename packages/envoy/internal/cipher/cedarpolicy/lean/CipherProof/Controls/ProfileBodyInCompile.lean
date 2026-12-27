/-
`profileBodyExpr` (`Proof/ProfileBody.lean`) is written out by hand. This file fails to build
unless it is the body of the profile loop inside the translated `compile`.

It looks through the definition of `compile.impl` for a term equal to the quoted loop, with the
captured locals as the variables of the Go. The loop must stand there once. The four altered copies
must not be found: the view keyed by a credential, the row stored among the credentials, two of the
captured cells exchanged, and two of the cells that only the early returns write exchanged.
-/
module

public import CipherProof.Proof.ProfileBody
public meta import Lean

@[expose] public section

noncomputable section

namespace CipherProof.Controls
open Perennial Perennial.CipherBridge
variable [GooseExts] [GoGlobalContext]

/-- A loop over the profile rows with the given body. -/
def profileLoopOver (body : Expr) : Expr :=
  App (App (Val (slice.forRange
      github_com.sjawhar.envoy.«internal».cipher.policyrev.ProfileRow.ty)) (Var "$range"))
    (Lam "$key" body)

def profileLoopInCompile : Expr :=
  profileLoopOver (profileBodyExpr (Var "c") (Var "row") (Var "revision")
    (Var "$res0") (Var "$res1") (Var "$res2"))

def profileLoopWrongEntity : Expr :=
  profileLoopOver (profileBodyWrongType (Var "c") (Var "row") (Var "revision")
    (Var "$res0") (Var "$res1") (Var "$res2"))

def profileLoopWrongStore : Expr :=
  profileLoopOver (profileBodyWrongMap (Var "c") (Var "row") (Var "revision")
    (Var "$res0") (Var "$res1") (Var "$res2"))

def profileLoopWrongCell : Expr :=
  profileLoopOver (profileBodyExpr (Var "c") (Var "revision") (Var "row")
    (Var "$res0") (Var "$res1") (Var "$res2"))

def profileLoopWrongResult : Expr :=
  profileLoopOver (profileBodyExpr (Var "c") (Var "row") (Var "revision")
    (Var "$res0") (Var "$res2") (Var "$res1"))

end CipherProof.Controls

open Lean Meta Elab in
run_cmd Command.liftTermElabM do
  let impl := ``Perennial.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile.impl
  let some (.defnInfo d) := (← getEnv).find? impl | throwError "UNKNOWN: no definition {impl}"
  lambdaTelescope d.value fun xs body => do
    let body ← instantiateMVars body
    let quoted : List Name := [``CipherProof.Controls.profileLoopOver,
      ``Perennial.CipherBridge.profileBodyExpr, ``Perennial.CipherBridge.profileBodyWrongType,
      ``Perennial.CipherBridge.profileBodyWrongMap, ``Perennial.CipherBridge.profileBodyExprOf]
    let mut verdicts : Array Nat := #[]
    for name in [``CipherProof.Controls.profileLoopInCompile,
        ``CipherProof.Controls.profileLoopWrongEntity, ``CipherProof.Controls.profileLoopWrongStore,
        ``CipherProof.Controls.profileLoopWrongCell,
        ``CipherProof.Controls.profileLoopWrongResult] do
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
      throwError "profileBodyExpr is not the profile loop's body, or an altered copy was found: {verdicts}"
