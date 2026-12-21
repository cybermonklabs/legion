import Lean

open Lean System

namespace GooseCheck

private def header := "package\tfunction\tgo_file_line\tstate\ttheorem\tstatement"

private abbrev FunctionKey := String × String

private structure Row where
  key : FunctionKey
  location : String
  proof : Option (Name × Name)

private def codeRoot := `Legion.Code.github_com.sjawhar.legion.daemon.internal.core
private def goNamespace := `Perennial.github_com.sjawhar.legion.daemon.internal.core

private def packages : Array (String × Name × Name) := #[("workflow", codeRoot ++ `workflow, goNamespace ++ `workflow),
  ("daemon", codeRoot ++ `daemon, goNamespace ++ `daemon), ("core", codeRoot, goNamespace)]

private def dottedName (s : String) : Name :=
  (s.splitOn ".").foldl Name.str .anonymous

private def parseRows (text : String) : Except String (Array Row) := do
  let first :: rest := text.splitOn "\n" | unreachable!
  if first.isEmpty && rest.all String.isEmpty then
    return #[]
  unless first == header do throw "invalid functions.tsv header"
  let mut rows := #[]
  let mut seen : Std.HashSet FunctionKey := {}
  for (line, idx) in rest.zipIdx 2 do
    if line.isEmpty then continue
    let [pkg, fn, location, state, thm, stmt] := line.splitOn "\t"
      | throw s!"line {idx}: expected six tab-separated fields"
    let some (_, _, ns) := packages.find? (fun (name, _, _) => name == pkg)
      | throw s!"line {idx}: unknown package {pkg}"
    unless !fn.isEmpty && !location.isEmpty do
      throw s!"line {idx}: invalid function row: {pkg}.{fn} ({location})"
    let proof ← match state with
      | "proved" => do
        if [thm, stmt].any (fun field => field.isEmpty || field == "-") then
          throw s!"line {idx}: {pkg}.{fn} needs a theorem and a statement"
        let resolved := ns ++ dottedName thm
        -- The more specific package namespaces come first because core prefixes both children.
        let some (owner, _, _) := packages.find? (fun (_, _, ns) => ns.isPrefixOf resolved)
          | throw s!"line {idx}: proof theorem {resolved} has no package"
        unless owner == pkg do
          throw s!"line {idx}: proof theorem {resolved} belongs to {owner}, not {pkg}"
        pure (some (resolved, dottedName stmt))
      | "not-yet" =>
        if thm == "-" && stmt == "-" then pure none
        else throw s!"line {idx}: not-yet function {pkg}.{fn} names a theorem or statement"
      | _ => throw s!"line {idx}: {pkg}.{fn} has invalid state {state}"
    -- Goose drops the pointer marker from the method name. Go does not permit both
    -- a value method and a pointer method with the same name on the same type.
    let bare := if fn.startsWith "*" then (fn.drop 1).toString else fn
    let key := (pkg, bare)
    if seen.contains key then throw s!"line {idx}: duplicate function {pkg}.{fn}"
    seen := seen.insert key
    rows := rows.push { key, location, proof }
  return rows

private def sourceKind? (path : FilePath) : IO (Option IO.FS.FileType) := do
  match ← path.symlinkMetadata.toBaseIO with
  | .ok { type := .symlink, .. } => return some (← path.metadata).type
  | .ok data => return some data.type
  | .error (.noFileOrDirectory ..) => return none
  | .error e => throw e

private def sourceModules (root : FilePath) : IO (Array Name) := do
  let mut names := #[]
  match ← sourceKind? root with
  | some .dir =>
    for path in ← root.walkDir do
      if path.extension == some "lean" then
        names := names.push ((path.withExtension "").components.foldl Name.str .anonymous)
  | none => pure ()
  | some _ => throw <| IO.userError s!"expected a directory at {root}"
  let rootFile := root.withExtension "lean"
  match ← sourceKind? rootFile with
  | some .file => names := names.push (root.components.foldl Name.str .anonymous)
  | none => pure ()
  | some _ => throw <| IO.userError s!"expected a file at {rootFile}"
  return names.qsort Name.lt

private def declModule (env : Environment) (decl : Name) : Name :=
  match env.getModuleIdxFor? decl with
  | some idx => env.header.moduleNames[idx.toNat]!
  | none => .anonymous

private def relativeName (ns : Name) : Name → List String
  | .str p s => if p == ns then [s] else relativeName ns p ++ [s]
  | _ => []

private def generatedFunction (env : Environment) (decl : Name) : Option FunctionKey := do
  -- Goose emits each Go function or method body as a declaration ending in `.impl`.
  let .str fn "impl" := decl | none
  let mod := declModule env decl
  let (pkg, _, ns) ← packages.find? (fun (_, root, ns) => root.isPrefixOf mod && ns.isPrefixOf fn)
  let parts := relativeName ns fn
  match parts with
  | [_] | [_, _] => return (pkg, String.intercalate "." parts)
  | _ => none

private structure Inventory where
  theorems : Array Name := #[]
  axioms : Array Name := #[]
  functions : Array FunctionKey := #[]

private def inventory (env : Environment) : Inventory :=
  env.constants.fold (init := {}) fun acc name info =>
    match info with
    | .thmInfo _ =>
      if (`Legion.Proof).isPrefixOf (declModule env name) then
        { acc with theorems := acc.theorems.push name }
      else acc
    | .axiomInfo _ =>
      if (`Legion.Proof).isPrefixOf (declModule env name) then
        { acc with axioms := acc.axioms.push name }
      else acc
    | .defnInfo _ =>
      if let some fn := generatedFunction env name then
        { acc with functions := acc.functions.push fn }
      else acc
    | _ => acc

private def allowedAxioms : Array Name := #[`propext, `Classical.choice, `Quot.sound]

private def unexpectedAxiom (decls : Array Name) : CoreM (Option String) := do
  for thm in decls do
    let axioms ← collectAxioms thm
    if let some ax := axioms.find? (!allowedAxioms.contains ·) then
      return some s!"{thm} depends on forbidden axiom {ax}"
  return none

private def statementMatches (env : Environment) (proof : TheoremVal) (spec : DefinitionVal) : IO Bool := do
  if spec.levelParams.length != proof.levelParams.length then return false
  let comparison : MetaM Bool := do
    let levels := proof.levelParams.map Level.param
    let type := spec.type.instantiateLevelParams spec.levelParams levels
    -- Use the type's binders, not the syntax of the definition's body.
    Meta.withTransparency .all <| Meta.forallTelescopeReducing type fun xs resultType => do
      unless ← Meta.isDefEq resultType (mkSort Level.zero) do return false
      let conclusion := mkAppN (mkConst spec.name levels) xs
      let expected ← Meta.mkForallFVars xs conclusion
      Meta.isDefEq proof.type expected
  comparison.run'.toIO' { fileName := "GooseCheck", fileMap := default } { env }

private def check (env : Environment) (rows : Array Row) (inv : Inventory) : IO Nat := do
  if let some ax := (inv.axioms.qsort Name.lt)[0]? then
    throw <| IO.userError s!"forbidden axiom {ax} declared under Legion.Proof"
  let axiomError ← (unexpectedAxiom (inv.theorems.qsort Name.lt)).toIO'
    { fileName := "GooseCheck", fileMap := default } { env }
  if let some error := axiomError then
    throw <| IO.userError error
  let mut listed : Std.HashSet FunctionKey := {}
  let mut proved := 0
  let generated := inv.functions.foldl (fun s key => s.insert key) ({} : Std.HashSet FunctionKey)
  for row in rows do
    let (pkg, fn) := row.key
    let label := s!"{pkg}.{fn} ({row.location})"
    unless generated.contains row.key do
      throw <| IO.userError s!"row {label} has no generated function"
    listed := listed.insert row.key
    if let some (thm, stmt) := row.proof then
      let some (.thmInfo p) := env.find? thm
        | throw <| IO.userError s!"{label}: missing proof theorem {thm}"
      unless (`Legion.Proof).isPrefixOf (declModule env thm) do
        throw <| IO.userError s!"{label}: theorem {thm} is not under Legion.Proof"
      let some (.defnInfo s) := env.find? stmt
        | throw <| IO.userError s!"{label}: missing statement definition {stmt}"
      unless (`Legion.Statements).isPrefixOf (declModule env stmt) do
        throw <| IO.userError s!"{label}: statement {stmt} is not under Legion.Statements"
      unless ← statementMatches env p s do
        throw <| IO.userError s!"{label}: type does not match: {thm} and {stmt}"
      proved := proved + 1
  for fn in inv.functions.qsort (fun (p, f) (q, g) => p < q || (p == q && f < g)) do
    unless listed.contains fn do
      throw <| IO.userError s!"generated function {fn.1}.{fn.2} has no row"
  return proved

private def run (path : String) : IO UInt32 := do
  let rows ← IO.ofExcept (parseRows (← IO.FS.readFile path))
  if rows.isEmpty then
    IO.eprintln s!"UNKNOWN: {path} has no function rows"
    return 2
  let mods? ← try
    let proofs ← sourceModules (FilePath.mk "Legion/Proof")
    let statements ← sourceModules (FilePath.mk "Legion/Statements")
    pure (some (proofs ++ statements ++ packages.map (fun (_, root, _) => root)))
  catch e =>
    IO.eprintln s!"UNKNOWN: cannot enumerate proof and statement modules: {e}"
    pure none
  let some mods := mods? | return 2
  initSearchPath (← findSysroot)
  let env ← importModules (mods.map fun name => { module := name }) {} (level := .private)
  let inv := inventory env
  if inv.theorems.isEmpty then
    IO.eprintln "UNKNOWN: no proof theorems under Legion.Proof"
    return 2
  let proved ← check env rows inv
  IO.println s!"goosecheck: {inv.theorems.size} theorems checked; {rows.size} functions, {proved} proved"
  return 0

end GooseCheck

def main (args : List String) : IO UInt32 := do
  let [path] := args | IO.eprintln "usage: lake exe goosecheck functions.tsv" *> pure 1
  try GooseCheck.run path catch e =>
    IO.eprintln s!"goosecheck: {e}"
    return 1
