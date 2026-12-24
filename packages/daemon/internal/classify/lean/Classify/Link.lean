import LeanWire
import Classify.Glue

/-!
# The wire of the copy

How the comparison in `classify_lean_test.go` hands a record and a fact to the copy and reads back
what the copy's functions answer. A record crosses as JSON with `record.PullRequest`'s fields by
their Go names: a slice as `null` (nil) or an array, a time as `[seconds, nanoseconds, location]`
from the Unix epoch, which holds every Go time exactly, its location "" for UTC and `Local` for
`time.Local`, and `*int` as `null` or a number. Every field of the Go side's wire types is written,
none `omitempty`, so a key an object lacks is a wire the two sides do not agree on: the reader
refuses it, as it refuses a time in another location, rather than read Go's zero. Both the program
`lake build` writes (`Main.lean`) and the library the Go test links (`link.go`) answer a line
through `serveLine`, so the two read one protocol.

This file is no part of what the copy proves: it is the boundary the comparison crosses, and the
comparison is its only check.
-/

namespace Classify.Link

open LeanWire Classify

/-! ## Reading -/

/-- The value of key `k` of the object `j`. -/
def field (j : J) (k at_ : String) : Except String J :=
  match j with
  | .obj kvs =>
    match kvs.lookup k with
    | some v => .ok v
    | none => .error s!"{at_}: no field {k}"
  | _ => .error s!"{at_}: expected an object"

/-- A time: whole seconds from the Unix epoch, the nanoseconds of the second as Go's `Nanosecond`
gives them, and the location. -/
def time? (j : J) (at_ : String) : Except String Time := do
  let (s, ns, loc) ← match j with
    | .arr [.num s, .num ns, .str loc] => pure (s, ns, loc)
    | _ => throw s!"{at_}: expected a time as [seconds, nanoseconds, location]"
  if ns < 0 ∨ ns ≥ 1000000000 then throw s!"{at_}: {ns} nanoseconds, outside one second"
  let loc := match loc with
    | "" => Loc.utc
    | "Local" => Loc.«local»
    | id => Loc.other id
  return ⟨s * 1000000000 + ns, loc⟩

def str (j : J) (k at_ : String) : Except String String := do (← field j k at_).str? s!"{at_}.{k}"
def bool (j : J) (k at_ : String) : Except String Bool := do (← field j k at_).bool? s!"{at_}.{k}"
def int (j : J) (k at_ : String) : Except String Int := do (← field j k at_).int? s!"{at_}.{k}"
def tm (j : J) (k at_ : String) : Except String Time := do time? (← field j k at_) s!"{at_}.{k}"

/-- A Go slice field: `null` for nil, an array of what `f` reads otherwise. -/
def slice {α : Type} (j : J) (k at_ : String) (f : J → String → Except String α) : Except String (Slice α) := do
  (← field j k at_).slice? s!"{at_}.{k}" f

/-- A Go pointer field: `null` for nil, what `f` reads otherwise. -/
def opt {α : Type} (j : J) (k at_ : String) (f : J → String → Except String α) : Except String (Option α) := do
  match ← field j k at_ with
  | .null => pure none
  | v => some <$> f v s!"{at_}.{k}"

/-- An object field, read by `f`. -/
def nested {α : Type} (j : J) (k at_ : String) (f : J → String → Except String α) : Except String α := do
  f (← field j k at_) s!"{at_}.{k}"

def strList (j : J) (at_ : String) : Except String String := j.str? at_

def push? (j : J) (at_ : String) : Except String Push := do
  return { sha := ← str j "sha" at_, before := ← str j "before" at_, byReviewApp := ← bool j "byReviewApp" at_,
           sender := ← str j "sender" at_ }

def move? (j : J) (at_ : String) : Except String Move := do
  return { before := ← str j "before" at_, sha := ← str j "sha" at_, pushed := ← bool j "pushed" at_,
           repeats := ← slice j "repeats" at_ push? }

def named? (j : J) (at_ : String) : Except String Named := do
  return { before := ← str j "before" at_, sha := ← str j "sha" at_, sender := ← str j "sender" at_,
           time := ← tm j "at" at_ }

def runVerdict? (j : J) (at_ : String) : Except String RunVerdict := do
  return { id := ← int j "id" at_, conclusion := ← str j "conclusion" at_,
           githubConclusion := ← str j "githubConclusion" at_ }

def run? (j : J) (at_ : String) : Except String AttemptRun := do
  return { name := ← str j "name" at_, id := ← int j "id" at_, head := ← str j "head" at_,
           conclusion := ← str j "conclusion" at_, githubConclusion := ← str j "githubConclusion" at_,
           appId := ← int j "appId" at_, verdict := ← nested j "verdict" at_ runVerdict? }

def status? (j : J) (at_ : String) : Except String CommitStatus := do
  return { context := ← str j "context" at_, state := ← str j "state" at_, createdAt := ← tm j "createdAt" at_,
           head := ← str j "head" at_ }

def settlement? (j : J) (at_ : String) : Except String Settlement := do
  return { head := ← str j "head" at_, checkRuns := ← slice j "checkRuns" at_ run?,
           generation := ← int j "generation" at_, snapshot := ← str j "snapshot" at_,
           failing := ← slice j "failing" at_ strList, cancelled := ← slice j "cancelled" at_ strList,
           concluded := ← slice j "concluded" at_ run?, statuses := ← slice j "statuses" at_ status? }

/-- The fence fields of a record or a judgement, flat beside its other fields. -/
def fence? (j : J) (at_ : String) : Except String Fence := do
  return { checkedHead := ← str j "checkedHead" at_,
           failing := ← slice j "failing" at_ strList, cancelled := ← slice j "cancelled" at_ strList,
           checkRuns := ← slice j "checkRuns" at_ run?,
           generation := ← int j "generation" at_, snapshot := ← str j "snapshot" at_,
           statuses := ← slice j "statuses" at_ status? }

/-- The verdict fields of a record or a judgement, flat beside its other fields. -/
def verdict? (j : J) (at_ : String) : Except String Verdict := do
  return { mergeability := ← str j "mergeability" at_, mergeState := ← str j "mergeState" at_,
           stateReadAt := ← tm j "stateReadAt" at_, reviewsRequested := ← opt j "reviewsRequested" at_ J.int?,
           headChecks := ← str j "headChecks" at_, nullMergeableReads := ← int j "nullMergeableReads" at_,
           nullMergeableSince := ← tm j "nullMergeableSince" at_, evidenceReadAt := ← tm j "evidenceReadAt" at_ }

def judgement? (j : J) (at_ : String) : Except String Judgement := do
  return { head := ← str j "headSHA" at_, fence := ← fence? j at_,
           moves := ← slice j "moves" at_ move?, verdict := ← verdict? j at_ }

def step? (j : J) (at_ : String) : Except String RunStep := do
  return { head := ← str j "head" at_, before := ← str j "before" at_, sender := ← str j "sender" at_,
           syncedAt := ← tm j "syncedAt" at_, settlement := ← opt j "settlement" at_ settlement?,
           reopened := ← bool j "reopened" at_ }

def headRun? (j : J) (at_ : String) : Except String HeadRun := do
  return { anchor := ← nested j "anchor" at_ judgement?,
           pushes := ← slice j "pushes" at_ push?,
           names := ← slice j "names" at_ named?, since := ← tm j "since" at_,
           settled := ← slice j "settled" at_ settlement?,
           steps := ← slice j "steps" at_ step? }

def forwardRead? (j : J) (at_ : String) : Except String ForwardRead := do
  return { repo := ← str j "repo" at_, number := ← int j "number" at_,
           baseBranch := ← str j "baseBranch" at_, head := ← str j "head" at_, task := ← str j "task" at_,
           fromHead := ← str j "from" at_, clean := ← bool j "clean" at_,
           hasAnswer := ← bool j "hasAnswer" at_, carry := ← bool j "carry" at_ }

def pr? (j : J) (at_ : String) : Except String PR := do
  return { ci := { head := ← str j "headSHA" at_, fence := ← fence? j at_,
                   settled := ← slice j "settledHeads" at_ settlement? },
           headUpdatedAt := ← tm j "headUpdatedAt" at_,
           pushes := ← slice j "pushes" at_ push?,
           moves := ← slice j "moves" at_ move?, run := ← opt j "run" at_ headRun?, verdict := ← verdict? j at_,
           mergeReadFence := ← tm j "mergeReadFence" at_, state := ← str j "state" at_,
           repo := ← str j "repo" at_, number := ← int j "number" at_, base := ← str j "base" at_,
           task := ← str j "task" at_, forwardRead := ← opt j "forwardRead" at_ forwardRead? }

def input? (j : J) (at_ : String) : Except String Input := do
  match ← str j "kind" at_ with
  | "push" => return .push (← nested j "push" at_ push?)
  | "sync" => return .sync (← str j "head" at_) (← str j "before" at_) (← str j "sender" at_) (← tm j "at" at_)
  | "close" => return .close (← str j "head" at_) (← tm j "at" at_)
  | "settle" => return .settle (← nested j "settlement" at_ settlement?)
  | "reopen" => return .reopen (← str j "head" at_) (← tm j "at" at_)
  | "read" => return .read (← nested j "verdict" at_ verdict?)
  | k => throw s!"{at_}.kind: no fact {k}"

/-! ## Writing -/

def ofLoc : Loc → String
  | .utc => ""
  | .«local» => "Local"
  | .other id => id

def ofTime (t : Time) : J := .arr [.num (t.ns / 1000000000), .num (t.ns % 1000000000), .str (ofLoc t.loc)]

def ofPush (p : Push) : J :=
  .obj [("sha", .str p.sha), ("before", .str p.before), ("byReviewApp", .bool p.byReviewApp), ("sender", .str p.sender)]

def ofMove (m : Move) : J :=
  .obj [("before", .str m.before), ("sha", .str m.sha), ("pushed", .bool m.pushed), ("repeats", J.ofSlice ofPush m.repeats)]

def ofNamed (n : Named) : J :=
  .obj [("before", .str n.before), ("sha", .str n.sha), ("sender", .str n.sender), ("at", ofTime n.time)]

def ofRunVerdict (v : RunVerdict) : J :=
  .obj [("id", .num v.id), ("conclusion", .str v.conclusion), ("githubConclusion", .str v.githubConclusion)]

def ofRun (r : AttemptRun) : J :=
  .obj [("name", .str r.name), ("id", .num r.id), ("head", .str r.head), ("conclusion", .str r.conclusion),
        ("githubConclusion", .str r.githubConclusion), ("appId", .num r.appId), ("verdict", ofRunVerdict r.verdict)]

def ofStatus (s : CommitStatus) : J :=
  .obj [("context", .str s.context), ("state", .str s.state), ("createdAt", ofTime s.createdAt), ("head", .str s.head)]

def ofStrings (s : Slice String) : J := J.ofSlice .str s

def ofSettlement (s : Settlement) : J :=
  .obj [("head", .str s.head), ("checkRuns", J.ofSlice ofRun s.checkRuns), ("generation", .num s.generation),
        ("snapshot", .str s.snapshot), ("failing", ofStrings s.failing), ("cancelled", ofStrings s.cancelled),
        ("concluded", J.ofSlice ofRun s.concluded), ("statuses", J.ofSlice ofStatus s.statuses)]

def fenceFields (f : Fence) : List (String × J) :=
  [("checkedHead", .str f.checkedHead), ("failing", ofStrings f.failing), ("cancelled", ofStrings f.cancelled),
   ("checkRuns", J.ofSlice ofRun f.checkRuns), ("generation", .num f.generation), ("snapshot", .str f.snapshot),
   ("statuses", J.ofSlice ofStatus f.statuses)]

def verdictFields (v : Verdict) : List (String × J) :=
  [("mergeability", .str v.mergeability), ("mergeState", .str v.mergeState), ("stateReadAt", ofTime v.stateReadAt),
   ("reviewsRequested", J.ofOption .num v.reviewsRequested), ("headChecks", .str v.headChecks),
   ("nullMergeableReads", .num v.nullMergeableReads), ("nullMergeableSince", ofTime v.nullMergeableSince),
   ("evidenceReadAt", ofTime v.evidenceReadAt)]

def ofJudgement (j : Judgement) : J :=
  .obj ([("headSHA", .str j.head)] ++ fenceFields j.fence ++ [("moves", J.ofSlice ofMove j.moves)] ++ verdictFields j.verdict)

def ofStep (s : RunStep) : J :=
  .obj [("head", .str s.head), ("before", .str s.before), ("sender", .str s.sender), ("syncedAt", ofTime s.syncedAt),
        ("settlement", J.ofOption ofSettlement s.settlement), ("reopened", .bool s.reopened)]

def ofHeadRun (r : HeadRun) : J :=
  .obj [("anchor", ofJudgement r.anchor), ("pushes", J.ofSlice ofPush r.pushes), ("names", J.ofSlice ofNamed r.names),
        ("since", ofTime r.since), ("settled", J.ofSlice ofSettlement r.settled), ("steps", J.ofSlice ofStep r.steps)]

def ofCI (ci : CI) : J :=
  .obj ([("headSHA", .str ci.head)] ++ fenceFields ci.fence ++ [("settledHeads", J.ofSlice ofSettlement ci.settled)])

def ofForwardRead (r : ForwardRead) : J :=
  .obj [("repo", .str r.repo), ("number", .num r.number), ("baseBranch", .str r.baseBranch),
        ("head", .str r.head), ("task", .str r.task), ("from", .str r.fromHead), ("clean", .bool r.clean),
        ("hasAnswer", .bool r.hasAnswer), ("carry", .bool r.carry)]

def ofPR (pr : PR) : J :=
  .obj ([("headSHA", .str pr.ci.head), ("headUpdatedAt", ofTime pr.headUpdatedAt)] ++ fenceFields pr.ci.fence ++
        [("settledHeads", J.ofSlice ofSettlement pr.ci.settled), ("pushes", J.ofSlice ofPush pr.pushes),
         ("moves", J.ofSlice ofMove pr.moves), ("run", J.ofOption ofHeadRun pr.run)] ++ verdictFields pr.verdict ++
        [("mergeReadFence", ofTime pr.mergeReadFence), ("state", .str pr.state), ("repo", .str pr.repo),
         ("number", .num pr.number), ("base", .str pr.base), ("task", .str pr.task),
         ("forwardRead", J.ofOption ofForwardRead pr.forwardRead)])

def ofDropped (d : Dropped) : J :=
  .obj [("waiting", J.ofSlice ofPush d.waiting), ("repeat", J.ofOption ofPush d.repeatPush), ("copy", J.ofOption ofPush d.copy)]

def ofOutcome (o : CiOutcome) : J := .obj [("failing", ofStrings o.failing), ("cancelled", ofStrings o.cancelled)]

/-! ## The calls -/

/-- The predicates the fold's callers read, on `pr`, at each of `heads` and each of `clocks`. -/
def predicates (pr : PR) (heads : List String) (clocks : List Time) : J :=
  .obj [("settled", .bool (settled pr)), ("headRuns", J.ofSlice ofRun (headRuns pr)),
        ("checksConcludedOnHead", .bool (checksConcludedOnHead pr)), ("codeOnItsWay", .bool (codeOnItsWay pr)),
        ("approvalStands", .arr (heads.map fun h => .bool (approvalStands pr h))),
        ("approvalSetAside", .arr (heads.map fun h => .bool (approvalSetAside pr h))),
        ("headPushKnown", .arr (heads.map fun h => .bool (headPushKnown pr h))),
        ("movesBy", .arr (heads.map fun h => .bool (movesBy pr h))),
        ("repeatedClose", .arr (clocks.map fun t => .bool (repeatedClose pr t)))]

/-- What the fold's own functions answer on the record before a fact, for each call the fact's
handler makes and for the fold's other readers of that fact (`classify_lean_test.go`'s
`goCalls` is the Go side). -/
def calls (pr : PR) (x : Input) (since : Time) : J :=
  match x with
  | .push p =>
    .obj [("dropped", ofDropped (applyPushDropping pr p).2)]
  | .sync h b s t =>
    let late := lateLifecycle t pr.headUpdatedAt
    let named : Named := { before := b, sha := h, sender := s, time := t }
    .obj [("late", .bool late), ("needsHeadRead", .bool (synchronizeNeedsHeadRead pr named)),
          ("movesBy", .bool (movesBy pr h)), ("latest", ofTime (latestClock pr.headUpdatedAt t)),
          ("advanceSince", ofPR (advancePullRequestHead pr { before := b, sender := s, time := t, since := since } h)),
          ("nameMove", ofPR (nameMove pr named)), ("keptOriginalRun", .bool (nameMoveKeepsRun pr named))]
  | .close _ t =>
    .obj [("late", .bool (lateLifecycle t pr.headUpdatedAt)), ("repeated", .bool (repeatedClose pr t)),
          ("latest", ofTime (latestClock pr.headUpdatedAt t))]
  | .settle c =>
    let sf := settlementFor pr.ci c
    let af := applySettlement pr.ci.fence c
    let ac := applyCheckSettlement pr c
    .obj [("classified", .str (classifySettlement pr.ci.fence c).toString),
          ("compare", .str (compareAttemptSets pr.ci.fence.checkRuns c.checkRuns).toString),
          ("effective", ofOutcome (effectiveOutcome pr.ci.fence c)),
          ("settlementFor", .obj [("ci", ofCI sf.1), ("ok", .bool sf.2)]),
          ("applySettlement", .obj [("ci", ofCI { pr.ci with fence := af.1 }), ("ok", .bool af.2)]),
          ("changed", .bool ac.2)]
  | .reopen h t =>
    .obj [("late", .bool (lateLifecycle t pr.headUpdatedAt)), ("reopen", ofPR (reopen pr h)),
          ("latest", ofTime (latestClock pr.headUpdatedAt t))]
  | .read _ => .obj []

/-- `{"fn":"fact","pr":..,"input":..,"heads":[..],"clocks":[..],"since":t}`: the record after the
fact (`step`), the fold's answers on the record before it (`calls`), `JudgementChanged` between
the two, and the predicates on the record after it. -/
def fact (j : J) : Except String J := do
  let pr ← pr? (← field j "pr" "call") "pr"
  let x ← input? (← field j "input" "call") "input"
  let heads ← (← field j "heads" "call").list? "heads" strList
  let clocks ← (← field j "clocks" "call").list? "clocks" time?
  let since ← tm j "since" "call"
  let after := step pr x
  return .obj [("after", ofPR after), ("calls", calls pr x since), ("judgementChanged", .bool (judgementChanged pr after)),
               ("predicates", predicates after heads clocks)]

def dispatch (j : J) : Except String J := do
  match ← str j "fn" "call" with
  | "fact" => fact j
  | f => throw s!"no function {f}"

/-- One line of the call protocol, answered. -/
def serveLine (line : String) : String := serve dispatch line

/-- The entry point the Go test links (`link.go`). -/
@[export classify_serve]
def serveExport (line : String) : String := serveLine line

end Classify.Link
