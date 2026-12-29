import Lean.Data.Json
import Airlock

open Lean Airlock

deriving instance FromJson, ToJson for Allow
deriving instance FromJson, ToJson for Kind
deriving instance FromJson, ToJson for Binding
deriving instance FromJson, ToJson for Rules
deriving instance FromJson, ToJson for Grant
deriving instance FromJson, ToJson for Request

structure Case where
  rules : Rules
  grant : Grant
  value : String
  request : Request
  deriving FromJson

def answer (c : Case) : Json :=
  let (allow, reason) := match decideReq c.rules c.grant c.value c.request with
    | .allow => (true, "")
    | .refuse e => (false, e)
  Json.mkObj [
    ("valid", toJson (validate c.rules)),
    ("allow", toJson allow),
    ("reason", toJson reason),
    ("rewrite", match rewriteReq c.rules c.grant c.value c.request with
      | some r => toJson r
      | none => Json.null)]

partial def loop (stdin : IO.FS.Stream) (stdout : IO.FS.Stream) : IO Unit := do
  let line ← stdin.getLine
  if line.isEmpty then return
  let out := match Json.parse line >>= fromJson? with
    | .ok (c : Case) => answer c
    | .error e => Json.mkObj [("error", toJson e)]
  stdout.putStrLn out.compress
  stdout.flush
  loop stdin stdout

def main : IO Unit := do
  loop (← IO.getStdin) (← IO.getStdout)
