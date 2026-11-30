import Lean.Data.Json
import Classify

/-! Line protocol, as the airlock model's (packages/envoy/internal/cipher/proxyrules/lean/Main.lean),
but the program holds one pull request across lines: one JSON command per stdin line, one JSON
answer per stdout line.

command = {"op": "reset"|"push"|"sync"|"close"|"settle"|"reopen"|"read", "push": Push|null,
           "head": "...", "before": "...", "sender": "...", "time": n, "cand": Settlement|null,
           "verdict": Verdict|null, "probe": ["sha", ...]}
answer  = {"state": PR, "dropped": Dropped (push), "changed": bool (settle), and for a settle the
           direct answers of ClassifySettlement, CompareAttemptSets, EffectiveOutcome,
           SettlementFor and ApplySettlement on the record before it; "preds": the predicates on
           the record after the step, at each sha of probe}
           or {"error": "..."} when the line does not parse.

A `reset` starts a new pull request at `head`. An Option field that is none is left out of the
answer (Lean's derived ToJson); the Go side drops its JSON nulls before comparing. -/

open Lean Classify

deriving instance FromJson, ToJson for Push
deriving instance FromJson, ToJson for Move
deriving instance FromJson, ToJson for Named
deriving instance FromJson, ToJson for AttemptRun
deriving instance FromJson, ToJson for CommitStatus
deriving instance FromJson, ToJson for Settlement
deriving instance FromJson, ToJson for Fence
deriving instance FromJson, ToJson for Verdict
deriving instance FromJson, ToJson for Judgement
deriving instance FromJson, ToJson for RunStep
deriving instance FromJson, ToJson for HeadRun
deriving instance FromJson, ToJson for CI
deriving instance FromJson, ToJson for PR
deriving instance FromJson, ToJson for Dropped

structure Cmd where
  op : String
  push : Option Push
  head : String
  before : String
  sender : String
  time : Nat
  cand : Option Settlement
  verdict : Option Verdict
  probe : List String
  deriving FromJson

def orderString : AttemptSetOrder → String
  | .newer => "newer"
  | .equal => "equal"
  | .older => "older"
  | .mixed => "mixed"

def preds (pr : PR) (probe : List String) : Json :=
  Json.mkObj [
    ("settled", toJson (settled pr)),
    ("headRuns", toJson (headRuns pr)),
    ("checksConcludedOnHead", toJson (checksConcludedOnHead pr)),
    ("codeOnItsWay", toJson (codeOnItsWay pr)),
    ("approvalStands", toJson (probe.map (approvalStands pr))),
    ("approvalSetAside", toJson (probe.map (approvalSetAside pr))),
    ("headPushKnown", toJson (probe.map (headPushKnown pr))),
    ("movesBy", toJson (probe.map (movesBy pr)))]

def answer (pr : PR) (c : Cmd) : Except String (PR × Json) := do
  let (next, extra) ← match c.op with
    | "reset" => pure (emptyPR c.head, [])
    | "push" =>
      match c.push with
      | some p =>
        let (n, d) := applyPushDropping pr p
        pure (n, [("dropped", toJson d)])
      | none => throw "push without push"
    | "sync" => pure (synchronize pr c.head c.before c.sender c.time, [])
    | "close" => pure (closeAt pr c.head c.time, [])
    | "settle" =>
      match c.cand with
      | some cand =>
        let (n, changed) := applyCheckSettlement pr cand
        let (sf, sfOk) := settlementFor pr.ci cand
        let (af, afOk) := applySettlement pr.ci.fence cand
        let eff := effectiveOutcome pr.ci.fence cand
        pure (n, [("changed", toJson changed),
          ("classified", toJson (classifySettlement pr.ci.fence cand).toString),
          ("compare", toJson (orderString (compareAttemptSets (pr.ci.fence.checkRuns.getD []) (cand.checkRuns.getD [])))),
          ("effective", toJson [eff.1, eff.2]),
          ("settlementFor", Json.mkObj [("state", toJson { pr with ci := sf }), ("ok", toJson sfOk)]),
          ("applySettlement", Json.mkObj [("state", toJson { pr with ci := { pr.ci with fence := af } }), ("ok", toJson afOk)])])
      | none => throw "settle without cand"
    | "reopen" => pure (reopen pr c.head, [])
    | "read" =>
      match c.verdict with
      | some v => pure ({ pr with verdict := v }, [])
      | none => throw "read without verdict"
    | op => throw s!"unknown op {op}"
  pure (next, Json.mkObj ([("state", toJson next)] ++ extra ++ [("preds", preds next c.probe)]))

partial def loop (pr : PR) (stdin : IO.FS.Stream) (stdout : IO.FS.Stream) : IO Unit := do
  let line ← stdin.getLine
  if line.isEmpty then return
  let (pr', out) := match Json.parse line >>= fromJson? >>= answer pr with
    | .ok (n, j) => (n, j)
    | .error e => (pr, Json.mkObj [("error", toJson e)])
  stdout.putStrLn out.compress
  stdout.flush
  loop pr' stdin stdout

def main : IO Unit := do
  loop (emptyPR "") (← IO.getStdin) (← IO.getStdout)
