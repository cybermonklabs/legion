/-
The closure `add` and the bodies of the two loops of `addBounds` (`Proof/AddBoundsBody.lean`) are quoted from
the translated text. This file fails to build unless each stands in the translated `addBounds` exactly once,
with the captured locals as the variables of the Go, and four altered copies of them do not.
-/
module

public import CipherProof.Proof.AddBoundsBody
public meta import Lean

@[expose] public section

noncomputable section

namespace CipherProof.Controls
open Perennial Perennial.CipherBridge
variable [GooseExts] [GoGlobalContext]

/-- A loop over a map of rows by name, with the given body. -/
def boundsLoopOver (row : go.GoType) (body : Expr) : Expr :=
  App (App (Val (map.forRange go.string row)) (Var "$range")) body

abbrev boundsCredRow := github_com.sjawhar.envoy.«internal».cipher.policyrev.CredentialRow.ty
abbrev boundsProfRow := github_com.sjawhar.envoy.«internal».cipher.policyrev.ProfileRow.ty

def boundsAdd : Expr := addClosureExpr (Var "limits") (Var "b")
def boundsAddWrongField : Expr := addClosureWrongField (Var "limits") (Var "b")
def boundsCreds : Expr := boundsLoopOver boundsCredRow (credBoundsBodyExpr (Var "scope") (Var "name") (Var "add"))
def boundsCredsWrongType : Expr :=
  boundsLoopOver boundsCredRow (credBoundsBodyWrongType (Var "scope") (Var "name") (Var "add"))
def boundsProfs : Expr :=
  boundsLoopOver boundsProfRow (profBoundsBodyExpr (Var "scope") (Var "name") (Var "p") (Var "add"))
def boundsProfsWrongType : Expr :=
  boundsLoopOver boundsProfRow (profBoundsBodyWrongType (Var "scope") (Var "name") (Var "p") (Var "add"))
def boundsProfsNoParent : Expr :=
  boundsLoopOver boundsProfRow (profBoundsBodyNoParent (Var "scope") (Var "name") (Var "p") (Var "add"))

end CipherProof.Controls

open Lean Meta Elab in
run_cmd Command.liftTermElabM do
  let impl := ``Perennial.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Compiled.addBounds.impl
  let some (.defnInfo d) := (← getEnv).find? impl | throwError "UNKNOWN: no definition {impl}"
  lambdaTelescope d.value fun xs body => do
    let body ← instantiateMVars body
    let quoted : List Name := [``CipherProof.Controls.boundsLoopOver, ``CipherProof.Controls.boundsCredRow,
      ``CipherProof.Controls.boundsProfRow, ``Perennial.CipherBridge.addClosureExpr,
      ``Perennial.CipherBridge.addClosureWrongField, ``Perennial.CipherBridge.credBoundsBodyExpr,
      ``Perennial.CipherBridge.credBoundsBodyWrongType, ``Perennial.CipherBridge.profBoundsBodyExpr,
      ``Perennial.CipherBridge.profBoundsBodyWrongType, ``Perennial.CipherBridge.profBoundsBodyNoParent,
      ``Perennial.CipherBridge.addClosureExprOf, ``Perennial.CipherBridge.credBoundsBodyOf,
      ``Perennial.CipherBridge.profBoundsBodyOf, ``Perennial.CipherBridge.zeroUidExpr,
      ``Perennial.CipherBridge.credParentExpr]
    let mut verdicts : Array Nat := #[]
    for name in [``CipherProof.Controls.boundsAdd, ``CipherProof.Controls.boundsAddWrongField,
        ``CipherProof.Controls.boundsCreds, ``CipherProof.Controls.boundsCredsWrongType,
        ``CipherProof.Controls.boundsProfs, ``CipherProof.Controls.boundsProfsWrongType,
        ``CipherProof.Controls.boundsProfsNoParent] do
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
    unless verdicts == #[1, 0, 1, 0, 1, 0, 0] do
      throwError "a quoted part of addBounds is not in it once, or an altered copy was found: {verdicts}"
