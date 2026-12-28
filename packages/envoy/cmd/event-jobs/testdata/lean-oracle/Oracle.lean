import Lean

open Lean Elab

structure SourceDeclaration where
  kind : String
  name : Option String
  deriving ToJson

structure CommandResult where
  start : Nat
  «end» : Nat
  syntaxKind : String
  declaration : Option SourceDeclaration
  placeholders : Nat
  usesSorry : Bool
  deriving ToJson

structure EnvironmentDeclaration where
  name : String
  userName : String
  start : Option Nat
  «end» : Option Nat
  selection : Option Nat
  usesSorry : Bool
  deriving ToJson

structure FileResult where
  accepted : Bool
  commands : Array CommandResult
  environment : Array EnvironmentDeclaration
  total : Nat
  diagnostics : Array String
  deriving ToJson

partial def countPlaceholders (stx : Syntax) : Nat :=
  if stx.getKind == ``Parser.Term.sorry ||
     stx.getKind == `Lean.Parser.Tactic.tacticSorry ||
     stx.getKind == `Lean.Parser.Tactic.tacticAdmit ||
     stx.getKind == `Lean.Parser.Tactic.Grind.sorry ||
     stx.getKind == `Lean.Parser.Tactic.Grind.grindAdmit then
    1
  else
    stx.getArgs.foldl (fun count child => count + countPlaceholders child) 0

partial def firstAtom (stx : Syntax) : Option String :=
  match stx with
  | .atom _ value => some value
  | .node _ _ args => args.findSome? firstAtom
  | _ => none

partial def declarationId (stx : Syntax) : Option Syntax :=
  if stx.isOfKind ``Parser.Command.declId then
    some stx[0]
  else if stx.getKind == nullKind then
    stx.getArgs.findSome? declarationId
  else
    none

partial def commandDeclaration (stx : Syntax) (ranges : Array EnvironmentDeclaration) : Option SourceDeclaration := do
  if stx.isOfKind ``Parser.Command.«in» then
    return ← commandDeclaration stx[2] ranges
  guard (stx.isOfKind ``Parser.Command.declaration)
  let body := stx[1]
  let keyword ← if body.isOfKind ``Parser.Command.instance then some "instance" else firstAtom body
  let name := do
    let id ← body.getArgs.findSome? declarationId
    let pos ← id.getPos?
    let entry ← ranges.find? (fun entry : EnvironmentDeclaration => entry.selection == some pos.byteIdx)
    pure entry.userName
  return { kind := keyword, name }

def commandResult (stx : Syntax) (ranges : Array EnvironmentDeclaration) (sorryWarnings : Array Nat) : Option CommandResult := do
  let range ← stx.getRange?
  let inside (pos : Nat) := range.start.byteIdx ≤ pos && pos < range.stop.byteIdx
  return {
    start := range.start.byteIdx
    «end» := range.stop.byteIdx
    syntaxKind := stx.getKind.toString
    declaration := commandDeclaration stx ranges
    placeholders := countPlaceholders stx
    usesSorry := sorryWarnings.any inside || ranges.any fun entry =>
      entry.usesSorry && entry.start.any inside
  }

def environmentDeclarations (env : Environment) (fileMap : FileMap) : Array EnvironmentDeclaration := Id.run do
  let mut entries := #[]
  let ranges := declRangeExt.toPersistentEnvExtension.getState (asyncMode := .local) env
  for (name, info) in env.constants.map₂ do
    let range := ranges.find? name
    entries := entries.push {
      name := name.toString
      userName := (privateToUserName name).toString
      start := range.map fun r => (fileMap.ofPosition r.range.pos).byteIdx
      «end» := range.map fun r => (fileMap.ofPosition r.range.endPos).byteIdx
      selection := range.map fun r => (fileMap.ofPosition r.selectionRange.pos).byteIdx
      usesSorry := info.type.hasSorry || (info.value? (allowOpaque := true)).any Expr.hasSorry
    }
  return entries.qsort fun a b =>
    a.start.getD 0 < b.start.getD 0 || (a.start == b.start && a.name < b.name)

def splitMutual (stx : Syntax) : Array Syntax :=
  if stx.isOfKind ``Parser.Command.mutual then stx[1].getArgs else #[stx]

def runFile (file : String) (cache : IO.Ref (Option (Array Import × Bool × Environment))) : IO FileResult := do
  let input ← IO.FS.readFile file
  let inputCtx := Parser.mkInputContext input file
  let (header, parserState, messages) ← Parser.parseHeader inputCtx
  let opts := Elab.async.set {} false
  let (initialEnv, messages) ← loadHeader header opts messages inputCtx cache
  let result ← IO.processCommands inputCtx parserState (Command.mkState initialEnv messages opts)
  let ranges := environmentDeclarations result.commandState.env inputCtx.fileMap
  let messages := result.commandState.messages
  let diagnostics := messages.reportedPlusUnreported.toArray
  let sorryWarnings := diagnostics.filterMap fun msg =>
    if msg.kind == `hasSorry then some (inputCtx.fileMap.ofPosition msg.pos).byteIdx else none
  let directives := #[header.raw[0], header.raw[1]] ++ header.raw[2].getArgs
  let commands := (directives ++ result.commands.filter (fun cmd => !cmd.isOfKind ``Parser.Command.eoi)).flatMap splitMutual
  let commands := commands.filterMap (fun cmd => commandResult cmd ranges sorryWarnings)
  return {
    accepted := !messages.hasErrors
    commands
    environment := ranges
    total := commands.foldl (fun total command => total + command.placeholders) 0
    diagnostics := ← diagnostics.mapM (fun msg => liftM msg.toString)
  }
where
  loadHeader (header : HeaderSyntax) opts (messages : MessageLog) inputCtx
      (cache : IO.Ref (Option (Array Import × Bool × Environment))) : IO (Environment × MessageLog) := do
    let imports := header.imports
    let isModule := header.isModule
    if let some (oldImports, oldIsModule, env) ← cache.get then
      if oldImports == imports && oldIsModule == isModule && messages.reportedPlusUnreported.isEmpty then
        return (env, messages)
    let (env, messages) ← Elab.processHeader header opts messages inputCtx (mainModule := `OracleInput)
    if messages.reportedPlusUnreported.isEmpty then
      cache.set (some (imports, isModule, env))
    return (env, messages)

unsafe def main (args : List String) : IO UInt32 := do
  if args.isEmpty then throw (IO.userError "usage: lean-oracle FILE...")
  initSearchPath (← findSysroot)
  enableInitializersExecution
  let cache ← IO.mkRef none
  for file in args do
    IO.println (toJson (← runFile file cache)).compress
  return 0
