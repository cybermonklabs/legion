import Lean

open Lean Elab Command

#eval show CommandElabM Unit from do
  let env ← getEnv
  let some category := Parser.getParserCategory? env `command
    | throwError "missing command parser category"
  let mut commands : Std.HashSet String := {}
  for (name, _) in category.tables.leadingTable do
    if let .str .anonymous token := name then
      commands := commands.insert token
  let tokens := (Parser.getTokenTable env).findPrefix "#"
  for token in tokens.qsort (· < ·) do
    let kind := if commands.contains token then "command" else "other"
    IO.println s!"{token}\t{kind}"
