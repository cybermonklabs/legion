import Lean
import Lake.Load.Workspace

open Lean Elab Language
open Lean.Parser.Command

namespace MergeProofReader

structure Placeholders where
  visited : Std.HashSet ExprStructEq := {}
  terms : Std.HashSet ExprStructEq := {}
  partialTerm : Bool := false

partial def collectPlaceholders (e : Expr) (found : Placeholders) : Placeholders := Id.run do
  if found.visited.contains ⟨e⟩ then return found
  let mut found := { found with visited := found.visited.insert ⟨e⟩ }
  match e with
  | .app .. =>
    let head := e.getAppFn
    if head.isConstOf ``sorryAx then
      if let some term := e.getSorry? then
        found := { found with terms := found.terms.insert ⟨term⟩ }
      else
        found := { found with partialTerm := true }
      -- Visit the arguments without counting shorter applications of this same sorryAx.
      return e.getAppArgs.foldl (fun found arg => collectPlaceholders arg found) found
    return e.getAppArgs.foldl (fun found arg => collectPlaceholders arg found)
      (collectPlaceholders head found)
  | .const n _ => return { found with partialTerm := found.partialTerm || n == ``sorryAx }
  | .lam _ type body _ | .forallE _ type body _ =>
    return collectPlaceholders body (collectPlaceholders type found)
  | .letE _ type value body _ =>
    return collectPlaceholders body (collectPlaceholders value (collectPlaceholders type found))
  | .mdata _ body | .proj _ _ body => return collectPlaceholders body found
  | _ => return found

-- Follow only helpers produced by this command. A command can also realize equations for an
-- older declaration, or use another declaration from the same mutual block.
def placeholderCount (after : Environment) (fresh mains : Std.HashSet Name) (root : Name) : Nat := Id.run do
  let mut visited : Std.HashSet Name := {}
  let mut pending := [root]
  let mut found : Placeholders := {}
  while let name :: rest := pending do
    pending := rest
    if visited.contains name then continue
    visited := visited.insert name
    let some info := after.find? name | continue
    for e in info.type :: (info.value? (allowOpaque := true)).toList do
      found := collectPlaceholders e found
      for used in e.getUsedConstants do
        if fresh.contains used && !mains.contains used then
          pending := used :: pending
  return if found.terms.isEmpty && found.partialTerm then 1 else found.terms.size

def constantKind : ConstantInfo → String
  | .thmInfo _ => "thm"
  | .defnInfo _ => "defn"
  | .axiomInfo _ => "axiom"
  | .opaqueInfo _ => "opaque"
  | .inductInfo _ => "induct"
  | .ctorInfo _ => "ctor"
  | .recInfo _ => "rec"
  | .quotInfo _ => "quot"

def declarationKeyword (body : Syntax) : Option String :=
  match body.getKind with
  | ``definition => some "def"
  | ``Lean.Parser.Command.abbrev => some "abbrev"
  | ``Lean.Parser.Command.theorem => some "theorem"
  | ``Lean.Parser.Command.opaque => some "opaque"
  | ``Lean.Parser.Command.instance => some "instance"
  | ``Lean.Parser.Command.axiom => some "axiom"
  | ``Lean.Parser.Command.inductive => some "inductive"
  | ``Lean.Parser.Command.coinductive => some "coinductive"
  | ``classInductive => some "class"
  | ``Lean.Parser.Command.structure => some (if body[0].isOfKind ``classTk then "class" else "structure")
  | _ => none

partial def coveringDeclaration (position : String.Pos.Raw) (stx : Syntax) : Option (Option String × Syntax) := do
  let range ← stx.getRange? (canonicalOnly := true)
  if position < range.start || range.stop < position then none
  else if stx.isOfKind ``Lean.Parser.Command.declaration then
    some (declarationKeyword stx[1], stx[1])
  else if stx.isOfKind `Batteries.Tactic.Lemma.lemmaCmd then
    some (some "lemma", stx[1])
  else if stx.isOfKind ``Lean.Parser.Command.deriving then
    some (some "deriving", stx)
  else if stx.isOfKind ``Lean.Parser.Command.in then
    coveringDeclaration position stx[2]
  else if stx.isOfKind ``Lean.Parser.Command.mutual then
    stx[1].getArgs.findSome? (coveringDeclaration position)
  else none

partial def syntaxCount (stx : Syntax) : Nat :=
  let own := match stx.getKind with
    | ``Lean.Parser.Term.sorry | ``Lean.Parser.Tactic.tacticSorry | ``Lean.Parser.Tactic.tacticAdmit
    | ``Lean.Parser.Tactic.Grind.sorry | ``Lean.Parser.Tactic.Grind.grindAdmit => 1
    | _ => 0
  own + stx.getArgs.foldl (fun total arg => total + syntaxCount arg) 0

structure Answer where
  declarations : Array Json := #[]
  customTheorems : Array String := #[]
  errors : Nat := 0

def collectDeclarations (fileMap : FileMap) (before after : Environment) (command : Syntax)
    (answer : Answer) : Answer := Id.run do
  -- Names reserved before this command belong to older declarations, even if the
  -- current command realizes their equations or other helpers for the first time.
  let fresh := after.constants.map₂.foldl (fun names name _ =>
    if before.constants.map₂.contains name || isReservedName before name then names
    else names.insert name) ({} : Std.HashSet Name)
  let mut declarations := #[]
  let mut answer := answer
  for name in fresh.toArray.qsort (fun a b => a.toString < b.toString) do
    let some info := after.find? name | continue
    let some ranges := declRangeExt.find? (asyncMode := .local) after name | continue
    let selection := ranges.selectionRange
    let start := fileMap.ofPosition selection.pos
    let site := coveringDeclaration start command
    let mut source := none
    if let some (keyword, decl) := site then
      let some kind := keyword | continue
      -- A synthetic constructor can share the identifier's selection. The recorded
      -- declaration must also cover the written command body.
      if kind != "deriving" then
        let some selected := (getDeclarationSelectionRef decl).getRange? (canonicalOnly := true) | continue
        let some body := decl.getRange? (canonicalOnly := true) | continue
        unless selected.start == start && selected.stop == fileMap.ofPosition selection.endPos &&
          fileMap.ofPosition ranges.range.pos <= body.start && body.stop <= fileMap.ofPosition ranges.range.endPos do
          continue
      source := some (kind, decl)
    let userName := (privateToUserName name).toString
    if let .thmInfo _ := info then
      unless #["theorem", "lemma", "instance", "deriving"].contains (source.map Prod.fst |>.getD "") do
        answer := { answer with customTheorems := answer.customTheorems.push userName }
        source := some ("", command)
    -- Syntax commands can add named parser and macro implementations, even with a range.
    let some (kind, declSyntax) := source | continue
    declarations := declarations.push (name, info, kind, declSyntax)
  let mains := declarations.foldl (fun names (name, _, _, _) => names.insert name) ({} : Std.HashSet Name)
  for (name, info, kind, declSyntax) in declarations do
    let userName := (privateToUserName name).toString
    answer := { answer with declarations := answer.declarations.push (Json.mkObj [
      ("kind", toJson kind), ("name", toJson userName), ("const", toJson (constantKind info)),
      ("count", toJson (placeholderCount after fresh mains name)),
      ("syntax_count", toJson (syntaxCount declSyntax))]) }
  return answer

def errorCount (snap : Snapshot) : Nat :=
  snap.diagnostics.msgLog.toList.countP (·.severity == .error)

partial def readCommands (fileMap : FileMap) (before : Environment)
    (task : SnapshotTask Lean.Language.Lean.CommandParsedSnapshot) (answer : Answer) : Answer := Id.run do
  let command := task.get
  let after := command.elabSnap.resultSnap.get.cmdState.env
  let errors := (toSnapshotTree command.elabSnap).getAll.foldl (fun n snap => n + errorCount snap)
    (errorCount command.toSnapshot)
  let answer := { answer with errors := answer.errors + errors }
  let answer := collectDeclarations fileMap before after command.stx answer
  if let some next := command.nextCmdSnap? then
    return readCommands fileMap after next answer
  return answer

def argumentOptions : List String → Options → IO Options
  | [], opts => pure opts
  | "-D" :: option :: args, opts => setArgumentOption option opts >>= argumentOptions args
  | arg :: args, opts => do
    if arg == "-D" then throw (IO.userError "missing value for -D")
    if arg.startsWith "-D" then
      setArgumentOption (arg.drop 2).toString opts >>= argumentOptions args
    else
      argumentOptions args opts
where
  setArgumentOption (option : String) (opts : Options) : IO Options := do
    let pos := option.find '='
    if h : pos.IsAtEnd then
      throw (IO.userError s!"expected name=value in -D{option}")
    else
      let name := (option.sliceTo pos).toName
      let value := (option.sliceFrom (pos.next h)).copy
      if let some decl := (← getOptionDecls).find? name then
        Lean.Language.Lean.setOption opts decl name value
      else
        -- An imported module can register this option. Lean reparses it after loading imports.
        pure (opts.set name value)

def jsonOptions (opts : Options) : IO Json := do
  let some values := LeanOptions.fromOptions? opts | throw (IO.userError "unsupported Lean option value")
  return Json.mkObj (values.values.toList.map fun (name, value) => (name.toString, toJson value))

def loadOptions (root : System.FilePath) (files : List String) : IO Unit := do
  let lean : Lake.LeanInstall := { sysroot := ← findSysroot, githash := Lean.githash }
  let env ← (Lake.Env.compute (Lake.LakeInstall.ofLean lean) lean none (some true)).adapt IO.userError
  let stderr ← IO.getStderr
  let some workspace ← (Lake.loadWorkspace { lakeEnv := env, wsDir := root }).run?'
      (fun entry => Lake.logToStream entry stderr .warning false)
    | throw (IO.userError "could not load the Lake workspace")
  for file in files do
    let module := workspace.root.findModuleBySrc? (root / file)
    let options ← match module with
      | none => pure (Json.mkObj [])
      | some mod => do
        let cli ← argumentOptions (mod.weakLeanArgs ++ mod.leanArgs).toList {}
        jsonOptions (cli.mergeBy (fun _ _ fromLake => fromLake) mod.leanOptions.toOptions)
    IO.println (Json.mkObj [
      ("file", toJson file), ("module", toJson (module.map (·.name.toString))),
      ("options", options), ("lean_path", toJson (workspace.leanPath.map (·.toString)))]).compress

def readOptions (json : String) : IO Options := do
  let .ok values := Json.parse json >>= Json.getObj? | throw (IO.userError "invalid reader options JSON")
  let mut opts := Options.empty
  for (name, value) in values.toList do
    let .ok (value : LeanOptionValue) := fromJson? value
      | throw (IO.userError s!"invalid value for Lean option {name}")
    opts := opts.set name.toName value.toDataValue
  return (Lean.internal.cmdlineSnapshots.set (Elab.async.set opts false) false)

unsafe def readFile (file : String) (name : Name) (opts : Options) : IO Unit := do
  initSearchPath (← findSysroot)
  enableInitializersExecution
  let input := Parser.mkInputContext (← IO.FS.readFile file) file
  let start ← IO.monoMsNow
  let setup (header : HeaderSyntax) := pure (.ok {
    mainModuleName := name, imports := header.imports, isModule := header.isModule, opts
  })
  let parsed ← Lean.Language.Lean.process setup none { input with }
  let processed := parsed.result?.map (·.processedSnap.get)
  let imported ← IO.monoMsNow
  let mut headerErrors := errorCount parsed.toSnapshot + errorCount parsed.metaSnap.get.toSnapshot
  if let some snapshot := processed then
    headerErrors := headerErrors + errorCount snapshot.toSnapshot + errorCount snapshot.metaSnap.get.toSnapshot
  let answer ← match processed.bind (·.result?) with
    | some ready => pure (readCommands input.fileMap ready.cmdState.env ready.firstCmdSnap {})
    | none =>
      if headerErrors > 0 then pure {} else throw (IO.userError "Lean did not process the module header")
  let finished ← IO.monoMsNow
  IO.println (Json.mkObj [
    ("v", toJson (1 : Nat)), ("file", toJson file), ("module", toJson name.toString),
    ("header_errors", toJson headerErrors), ("errors", toJson answer.errors),
    ("import_ms", toJson (imported - start)), ("elab_ms", toJson (finished - imported)),
    ("declarations", toJson answer.declarations),
    ("custom_command_theorems", toJson answer.customTheorems)]).compress

end MergeProofReader

unsafe def main : List String → IO Unit
  | "options" :: root :: files => MergeProofReader.loadOptions root files
  | ["read", file, name, options] => do
    MergeProofReader.readFile file name.toName (← MergeProofReader.readOptions options)
  | _ => throw (IO.userError "usage: Reader (options ROOT FILE... | read FILE MODULE OPTIONS)")
