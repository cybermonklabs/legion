import Classify.Run
import Classify.Json

/-!
The boundary with Go: one exported C function, `lc_step`, takes one JSON request and returns one
JSON answer. The Go side (`lean_wire.go`) writes every slice as `null` when nil and as an array
when not, and every time as `[seconds, nanoseconds]` since the Unix epoch, so nothing is lost
either way.

request = {"op": "...", "pr": PR, ...the op's arguments}
answer  = {"pr": PR, ...the op's results} | {"error": "..."}
-/
namespace Classify.Wire

open Classify Classify.Json

class ToJ (α : Type) where
  toJ : α → J

class FromJ (α : Type) where
  fromJ : J → Except String α

export ToJ (toJ)
export FromJ (fromJ)

instance : ToJ String := ⟨J.str⟩
instance : FromJ String := ⟨fun | .str s => .ok s | .null => .ok "" | _ => .error "want a string"⟩
instance : ToJ Int := ⟨J.num⟩
instance : FromJ Int := ⟨fun | .num n => .ok n | .null => .ok 0 | _ => .error "want an integer"⟩
instance : ToJ Bool := ⟨J.bool⟩
instance : FromJ Bool := ⟨fun | .bool b => .ok b | .null => .ok false | _ => .error "want a boolean"⟩

instance {α : Type} [ToJ α] : ToJ (List α) := ⟨fun xs => .arr (xs.map toJ)⟩
instance {α : Type} [FromJ α] : FromJ (List α) :=
  ⟨fun | .arr xs => xs.mapM fromJ | _ => .error "want an array"⟩

/-- `null` is `none`: a nil slice, a nil pointer. -/
instance {α : Type} [ToJ α] : ToJ (Option α) := ⟨fun | none => .null | some x => toJ x⟩
instance {α : Type} [FromJ α] : FromJ (Option α) := ⟨fun | .null => .ok none | j => some <$> fromJ j⟩

def nano : Int := 1000000000

def timeToJ (t : Time) : J := .arr [.num (Int.ediv t nano), .num (Int.emod t nano)]

def timeFromJ : J → Except String Time
  | .arr [.num s, .num n] => .ok (s * nano + n)
  | .null => .ok zeroTime
  | _ => .error "want a time"

def field {α : Type} [FromJ α] (j : J) (k : String) : Except String α :=
  match fromJ (j.get k) with
  | .ok v => .ok v
  | .error e => .error s!"{k}: {e}"

def timeField (j : J) (k : String) : Except String Time :=
  match timeFromJ (j.get k) with
  | .ok v => .ok v
  | .error e => .error s!"{k}: {e}"

instance : ToJ AttemptRun := ⟨fun r => .obj [("name", toJ r.name), ("id", toJ r.id), ("head", toJ r.head),
  ("conclusion", toJ r.conclusion), ("githubConclusion", toJ r.githubConclusion)]⟩
instance : FromJ AttemptRun := ⟨fun j => do
  return { name := ← field j "name", id := ← field j "id", head := ← field j "head",
           conclusion := ← field j "conclusion", githubConclusion := ← field j "githubConclusion" }⟩

instance : ToJ CommitStatus := ⟨fun s => .obj [("context", toJ s.context), ("state", toJ s.state),
  ("createdAt", timeToJ s.createdAt), ("head", toJ s.head)]⟩
instance : FromJ CommitStatus := ⟨fun j => do
  return { context := ← field j "context", state := ← field j "state", createdAt := ← timeField j "createdAt",
           head := ← field j "head" }⟩

instance : ToJ Push := ⟨fun p => .obj [("sha", toJ p.sha), ("before", toJ p.before), ("byReviewApp", toJ p.byReviewApp),
  ("sender", toJ p.sender)]⟩
instance : FromJ Push := ⟨fun j => do
  return { sha := ← field j "sha", before := ← field j "before", byReviewApp := ← field j "byReviewApp",
           sender := ← field j "sender" }⟩

instance : ToJ Move := ⟨fun m => .obj [("before", toJ m.before), ("sha", toJ m.sha), ("pushed", toJ m.pushed),
  ("repeats", toJ m.repeats)]⟩
instance : FromJ Move := ⟨fun j => do
  return { before := ← field j "before", sha := ← field j "sha", pushed := ← field j "pushed",
           repeats := ← field j "repeats" }⟩

instance : ToJ Named := ⟨fun n => .obj [("before", toJ n.before), ("sha", toJ n.sha), ("sender", toJ n.sender),
  ("at", timeToJ n.clock)]⟩
instance : FromJ Named := ⟨fun j => do
  return { before := ← field j "before", sha := ← field j "sha", sender := ← field j "sender",
           clock := ← timeField j "at" }⟩

instance : ToJ Settlement := ⟨fun s => .obj [("head", toJ s.head), ("checkRuns", toJ s.checkRuns),
  ("generation", toJ s.generation), ("snapshot", toJ s.snapshot), ("failing", toJ s.failing),
  ("cancelled", toJ s.cancelled), ("statuses", toJ s.statuses)]⟩
instance : FromJ Settlement := ⟨fun j => do
  return { head := ← field j "head", checkRuns := ← field j "checkRuns", generation := ← field j "generation",
           snapshot := ← field j "snapshot", failing := ← field j "failing", cancelled := ← field j "cancelled",
           statuses := ← field j "statuses" }⟩

instance : ToJ Candidate := ⟨fun s => .obj [("head", toJ s.head), ("checkRuns", toJ s.checkRuns),
  ("generation", toJ s.generation), ("snapshot", toJ s.snapshot), ("failing", toJ s.failing),
  ("cancelled", toJ s.cancelled), ("statuses", toJ s.statuses)]⟩
instance : FromJ Candidate := ⟨fun j => do
  return { head := ← field j "head", checkRuns := ← field j "checkRuns", generation := ← field j "generation",
           snapshot := ← field j "snapshot", failing := ← field j "failing", cancelled := ← field j "cancelled",
           statuses := ← field j "statuses" }⟩

def verdictFields (v : Verdict) : List (String × J) :=
  [("mergeability", toJ v.mergeability), ("mergeState", toJ v.mergeState), ("reviewsRequested", toJ v.reviewsRequested),
   ("headChecks", toJ v.headChecks), ("nullMergeableReads", toJ v.nullMergeableReads),
   ("nullMergeableSince", timeToJ v.nullMergeableSince), ("evidenceReadAt", timeToJ v.evidenceReadAt),
   ("stateReadAt", timeToJ v.stateReadAt)]

def verdictFrom (j : J) : Except String Verdict := do
  return { mergeability := ← field j "mergeability", mergeState := ← field j "mergeState",
           reviewsRequested := ← field j "reviewsRequested", headChecks := ← field j "headChecks",
           nullMergeableReads := ← field j "nullMergeableReads", nullMergeableSince := ← timeField j "nullMergeableSince",
           evidenceReadAt := ← timeField j "evidenceReadAt", stateReadAt := ← timeField j "stateReadAt" }

instance : ToJ Judgement := ⟨fun x => .obj ([("headSha", toJ x.headSHA), ("checkedHead", toJ x.checkedHead),
  ("failing", toJ x.failing), ("cancelled", toJ x.cancelled), ("checkRuns", toJ x.checkRuns),
  ("generation", toJ x.generation), ("snapshot", toJ x.snapshot), ("statuses", toJ x.statuses),
  ("moves", toJ x.moves)] ++ verdictFields x.verdict)⟩
instance : FromJ Judgement := ⟨fun j => do
  return { headSHA := ← field j "headSha", checkedHead := ← field j "checkedHead", failing := ← field j "failing",
           cancelled := ← field j "cancelled", checkRuns := ← field j "checkRuns", generation := ← field j "generation",
           snapshot := ← field j "snapshot", statuses := ← field j "statuses", moves := ← field j "moves",
           verdict := ← verdictFrom j }⟩

instance : ToJ RunStep := ⟨fun s => .obj [("head", toJ s.head), ("before", toJ s.before), ("sender", toJ s.sender),
  ("syncedAt", timeToJ s.syncedAt), ("settlement", toJ s.settlement), ("reopened", toJ s.reopened)]⟩
instance : FromJ RunStep := ⟨fun j => do
  return { head := ← field j "head", before := ← field j "before", sender := ← field j "sender",
           syncedAt := ← timeField j "syncedAt", settlement := ← field j "settlement", reopened := ← field j "reopened" }⟩

instance : ToJ HeadRun := ⟨fun r => .obj [("anchor", toJ r.anchor), ("pushes", toJ r.pushes), ("names", toJ r.names),
  ("since", timeToJ r.since), ("settled", toJ r.settled), ("steps", toJ r.steps)]⟩
instance : FromJ HeadRun := ⟨fun j => do
  return { anchor := ← field j "anchor", pushes := ← field j "pushes", names := ← field j "names",
           since := ← timeField j "since", settled := ← field j "settled", steps := ← field j "steps" }⟩

instance : ToJ PR := ⟨fun x => .obj ([("headSha", toJ x.headSHA), ("headUpdatedAt", timeToJ x.headUpdatedAt),
  ("checkedHead", toJ x.checkedHead), ("failing", toJ x.failing), ("cancelled", toJ x.cancelled),
  ("checkRuns", toJ x.checkRuns), ("generation", toJ x.generation), ("snapshot", toJ x.snapshot),
  ("statuses", toJ x.statuses), ("settledHeads", toJ x.settledHeads), ("pushes", toJ x.pushes),
  ("moves", toJ x.moves), ("run", toJ x.run)] ++ verdictFields x.verdict)⟩
instance : FromJ PR := ⟨fun j => do
  return { headSHA := ← field j "headSha", headUpdatedAt := ← timeField j "headUpdatedAt",
           checkedHead := ← field j "checkedHead", failing := ← field j "failing", cancelled := ← field j "cancelled",
           checkRuns := ← field j "checkRuns", generation := ← field j "generation", snapshot := ← field j "snapshot",
           statuses := ← field j "statuses", settledHeads := ← field j "settledHeads", pushes := ← field j "pushes",
           moves := ← field j "moves", run := ← field j "run", verdict := ← verdictFrom j }⟩

instance : FromJ Arrival := ⟨fun j => do
  return { before := ← field j "before", sender := ← field j "sender", clock := ← timeField j "at",
           since := ← timeField j "since" }⟩

instance : ToJ CiOutcome := ⟨fun o => .obj [("failing", toJ o.failing), ("cancelled", toJ o.cancelled)]⟩

/-- One request: the op names the Go function, and the answer carries what it returns. -/
def answer (req : J) : Except String J := do
  let op : String ← field req "op"
  let pr : PR ← field req "pr"
  let withPR (pr : PR) (rest : List (String × J)) : J := .obj (("pr", toJ pr) :: rest)
  match op with
  | "advance" =>
    let a : Arrival ← field req "arrival"
    let head : String ← field req "head"
    return withPR (advancePullRequestHead pr a head) []
  | "nameMove" =>
    let n : Named ← field req "named"
    match nameMoveChange pr n with
    | some pr' => return withPR pr' []
    | none => return .obj [("same", .bool true)]
  | "push" =>
    let p : Push ← field req "push"
    let (pr', d) := applyPushDropping pr p
    return withPR pr' [("dropped", .obj [("waiting", toJ d.waiting), ("repeat", toJ d.repeated), ("copy", toJ d.copied)])]
  | "checkSettlement" =>
    let c : Candidate ← field req "candidate"
    match applyCheckSettlementChange pr c with
    | some (pr', ok) => return withPR pr' [("ok", toJ ok)]
    | none => return .obj [("same", .bool true), ("ok", .bool false)]
  | "reopen" =>
    let head : String ← field req "head"
    return withPR (reopen pr head) []
  | "applySettlement" =>
    let c : Candidate ← field req "candidate"
    let (pr', ok) := applySettlement pr c
    return withPR pr' [("ok", toJ ok)]
  | "settlementFor" =>
    let c : Candidate ← field req "candidate"
    let (pr', ok) := settlementFor pr c
    return withPR pr' [("ok", toJ ok)]
  | "classifySettlement" =>
    let c : Candidate ← field req "candidate"
    return .obj [("class", toJ (classifySettlement pr c).toString)]
  | "effectiveOutcome" =>
    let c : Candidate ← field req "candidate"
    return .obj [("outcome", toJ (effectiveOutcome pr c))]
  | "compareAttemptSets" =>
    let stored : Slice AttemptRun ← field req "stored"
    let incoming : Slice AttemptRun ← field req "incoming"
    return .obj [("order", toJ (compareAttemptSets stored incoming).toString)]
  | "judgementChanged" =>
    let after : PR ← field req "after"
    return .obj [("ok", toJ (judgementChanged pr after))]
  | "settled" => return .obj [("ok", toJ (settled pr))]
  | "headRuns" => return .obj [("runs", toJ (headRuns pr))]
  | "checksConcludedOnHead" => return .obj [("ok", toJ (checksConcludedOnHead pr))]
  | "codeOnItsWay" => return .obj [("ok", toJ (codeOnItsWay pr))]
  | "approvalStands" =>
    let reviewed : String ← field req "head"
    return .obj [("ok", toJ (approvalStands pr reviewed))]
  | "movesBy" =>
    let head : String ← field req "head"
    return .obj [("ok", toJ (movesBy pr head))]
  | "lateLifecycle" =>
    let observed ← timeField req "observed"
    let applied ← timeField req "applied"
    return .obj [("ok", toJ (lateLifecycle observed applied))]
  | "latestClock" =>
    let applied ← timeField req "applied"
    let observed ← timeField req "observed"
    return .obj [("time", timeToJ (latestClock applied observed))]
  | _ => throw s!"unknown op {op}"

/-- The C entry point the Go build calls: one JSON request in, one JSON answer out. -/
@[export lc_step]
def step (request : String) : String :=
  match parse request >>= answer with
  | .ok j => j.compress
  | .error e => (J.obj [("error", .str e)]).compress

end Classify.Wire
