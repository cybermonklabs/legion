/-
The body of the callback of `Inspect` (`Proof/VisitBody.lean`) is quoted from the translated text. This file fails to build
unless it stands in the translated `principalIdentityNames` exactly once, with the captured locals as the variables of the
Go, and two altered copies of it do not.
-/
module

public import CipherProof.Proof.VisitBody
public meta import Lean

@[expose] public section

noncomputable section

namespace CipherProof.Controls
open Perennial Perennial.CipherBridge
variable [GooseExts] [GoGlobalContext]

def visitInNames : Expr := Lam "node" (visitBody (Var "names") (Var "fixed") (Var "ok"))
def visitInNamesWrongAttribute : Expr := Lam "node" (visitBodyWrongAttribute (Var "names") (Var "fixed") (Var "ok"))
def visitInNamesWrongOk : Expr := Lam "node" (visitBodyWrongOk (Var "names") (Var "fixed") (Var "ok"))

end CipherProof.Controls

open Lean Meta Elab in
run_cmd Command.liftTermElabM do
  let impl := ``Perennial.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames.impl
  let some (.defnInfo d) := (← getEnv).find? impl | throwError "UNKNOWN: no definition {impl}"
  lambdaTelescope d.value fun xs body => do
    let body ← instantiateMVars body
    let quoted : List Name := [``Perennial.CipherBridge.visitBody, ``Perennial.CipherBridge.visitBodyWrongAttribute,
      ``Perennial.CipherBridge.visitBodyWrongOk, ``Perennial.CipherBridge.visitBodyOf]
    let mut verdicts : Array Nat := #[]
    for name in [``CipherProof.Controls.visitInNames, ``CipherProof.Controls.visitInNamesWrongAttribute,
        ``CipherProof.Controls.visitInNamesWrongOk] do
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
          else if e.approxDepth == want.approxDepth then
            if ← withReducible <| isDefEq e want then hits := hits + 1
        for c in e.getAppArgs do todo := todo.push c
        if e.isLambda || e.isLet then todo := todo.push e.bindingBody!
      if seen == 0 then throwError "UNKNOWN: nothing was compared with {name}"
      verdicts := verdicts.push hits
    unless verdicts == #[1, 0, 0] do
      throwError "the quoted callback of Inspect is not in principalIdentityNames once, or an altered copy was found: {verdicts}"
