/-
Check each name of expected-claims.txt in the environment that the imports below build: it is a
theorem, and it rests on `propext`, `Classical.choice` and `Quot.sound` alone.

A build log cannot show this. It can be cut short, and it is silent about a claim that is missing.

The first word of an error is the answer. FAILED: a claim rests on another axiom, `sorryAx`
included. UNKNOWN: the list or a name in it cannot be checked.
-/
import Lean
import CipherProof.Statements.Compile
import CipherProof.Proof.RowViews
import CipherProof.Proof.Contents
import CipherProof.Proof.Small
import CipherProof.Proof.Scoped
import CipherProof.Proof.Init
import CipherProof.Proof.Keys
import CipherProof.Proof.ErrorfRows
import CipherProof.Proof.Initialised
import CipherProof.Proof.RowSteps
import CipherProof.Proof.SetupLoops
import CipherProof.Proof.LoopEnds
import CipherProof.Proof.CompileRefuses
import CipherProof.Proof.ErrorfPolicy
import CipherProof.Proof.PolicyRow
import CipherProof.Proof.PolicyDuplicate
import CipherProof.Proof.PolicyRowEnds
import CipherProof.Proof.PolicyLoop
import CipherProof.Proof.SortGroups
import CipherProof.Proof.NodeTests
import CipherProof.Proof.Fixed
import CipherProof.Proof.Visit
import CipherProof.Proof.Names
import CipherProof.Proof.CompileRetains
import CipherProof.Proof.Covers
import CipherProof.Proof.AddBoundsLoops
import CipherProof.Proof.AddBounds
import CipherProof.Proof.NewNode
import CipherProof.Proof.DischargeNode
import CipherProof.Proof.Discharge
import CipherProof.Controls.Assumed
import CipherProof.Controls.Decide
import CipherProof.Controls.PremisesTogether
import CipherProof.Controls.ProfileRow
import CipherProof.Controls.SliceRange

open Lean

namespace AxiomCheckBridge

def admitted : List Name := [``propext, ``Classical.choice, ``Quot.sound]

run_cmd Elab.Command.liftTermElabM do
  let env ← getEnv
  let path := (← IO.getEnv "CIPHER_EXPECTED").getD "expected-claims-bridge.txt"
  unless ← System.FilePath.pathExists path do
    throwError "UNKNOWN: there is no list at {path}"
  let mut expected : Array Name := #[]
  let mut unknown : Array String := #[]
  let mut failed : Array String := #[]
  for line in (← IO.FS.readFile path).splitOn "\n" do
    if line.isEmpty || line.startsWith "#" then continue
    let name := line.toName
    if name.isAnonymous || name.toString (escape := false) != line then
      unknown := unknown.push s!"{line}: not a name"
    else if expected.contains name then
      unknown := unknown.push s!"{line}: listed twice"
    else
      expected := expected.push name
      match env.find? name with
      | some (.thmInfo _) =>
        let others := (← collectAxioms name).filter fun a => !admitted.contains a
        unless others.isEmpty do
          failed := failed.push s!"{line}: rests on {others.toList}"
      | some _ => unknown := unknown.push s!"{line}: not a theorem"
      | none => unknown := unknown.push s!"{line}: not in the environment"
  if expected.isEmpty then
    unknown := unknown.push s!"{path} lists no claim"
  let report := "\n".intercalate (failed ++ unknown).toList
  unless failed.isEmpty do throwError "FAILED\n{report}"
  unless unknown.isEmpty do throwError "UNKNOWN\n{report}"
  logInfo s!"PASSED: {expected.size} claims"

end AxiomCheckBridge
