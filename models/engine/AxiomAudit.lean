import Engine
import HistoricalControls
import Lean.Elab.Command
import Lean.Util.CollectAxioms

open Lean Elab Command

run_cmd do
  let env ← getEnv
  let env := env.setExporting true
  let modules := env.allImportedModuleNames
  let model := fun name : Name => Name.isPrefixOf `Engine name || Name.isPrefixOf `HistoricalControls name
  let exports := env.constants.fold (init := #[]) fun names n _ =>
    if (env.getModuleIdxFor? n).any (fun i => model modules[i.toNat]!) && (env.find? n).isSome
      then names.push n else names
  if exports.isEmpty then throwError "No exported engine declarations"
  -- The specification-to-proof map supplies required names independently of
  -- the imported environment. Enumeration alone would miss a deleted import.
  let readme ← IO.FS.readFile "README.md"
  let names := (readme.splitOn "`").zipIdx.filterMap fun (piece, index) =>
    if index % 2 == 1 && piece.startsWith "Engine." &&
      piece.toList.all (fun c => c.isAlphanum || c == '_' || c == '.' || c == '\'')
    then some piece.toName else none
  if names.isEmpty then throwError "The README names no declarations to audit"
  for n in names do
    unless exports.contains n do throwError "README declaration {n} is not exported by this build"
  let standard := #[`propext, `Classical.choice, `Quot.sound]
  for n in exports.qsort Name.quickLt do
    let axioms ← collectAxioms n
    logInfo m!"AXIOMS {n}: {axioms.toList}"
    unless axioms.all standard.contains do throwError "nonstandard axioms in {n}"
  logInfo m!"Audited {exports.size} exported engine declarations"
