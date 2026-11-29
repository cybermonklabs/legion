import Classify.Heads

/-!
The head run (`run.go`) and the exported step functions that open, extend and replay it
(`AdvancePullRequestHead`, `NameMove`, `ApplyPushDropping`, `ApplyCheckSettlement`, `Reopen`).
Each definition names the Go function it is.
-/
namespace Classify

/-- `judgementOf`. -/
def judgementOf (pr : PR) : Judgement :=
  { headSHA := pr.headSHA, checkedHead := pr.checkedHead, failing := pr.failing, cancelled := pr.cancelled,
    checkRuns := pr.checkRuns, generation := pr.generation, snapshot := pr.snapshot, statuses := pr.statuses,
    moves := pr.moves, verdict := pr.verdict }

/-- `withJudgement`. -/
def withJudgement (pr : PR) (j : Judgement) : PR :=
  let pr := { pr with headSHA := j.headSHA, checkedHead := j.checkedHead, failing := j.failing, cancelled := j.cancelled,
                      checkRuns := j.checkRuns, generation := j.generation, snapshot := j.snapshot,
                      statuses := j.statuses, moves := j.moves }
  if pr.verdict.mergeState == "" then { pr with verdict := j.verdict } else pr

/-- `candidateOf`. -/
def candidateOf (s : Settlement) : Candidate :=
  { head := s.head, checkRuns := s.checkRuns, generation := s.generation, snapshot := s.snapshot,
    failing := s.failing, cancelled := s.cancelled, statuses := s.statuses }

/-- `applyStep`. -/
def applyStep (pr : PR) (step : RunStep) (names : Slice Named) (since : Time) : PR × Bool × Slice Named :=
  if step.head != "" then
    advance pr { before := step.before, sender := step.sender, clock := step.syncedAt, since := since } step.head names
  else
    match step.settlement with
    | some s => ((settle pr (candidateOf s)).1, true, names)
    | none =>
      if step.reopened then
        ({ pr with checkedHead := "", failing := some [], cancelled := none, checkRuns := none, generation := 0,
                   snapshot := "", statuses := none }, true, names)
      else (pr, true, names)

/-- What `replayRun` keeps of the record before each step (its `state`). -/
structure ReplayState where
  judgement : Judgement
  pushes : Slice Push
  names : Slice Named
  since : Time
  settled : Slice Settlement

/-- What `replayRun` keeps of the record `cur` before a step. -/
def beforeOf (cur : PR) (names : Slice Named) (since : Time) : ReplayState :=
  { judgement := judgementOf cur, pushes := cur.pushes, names := names, since := since, settled := cur.settledHeads }

/-- The fold of `replayRun` over the run's steps: the record after them, the named moves, GitHub's
clock of the last head, the state before each step and the steps of a head judged unchained. -/
def replaySteps (st : PR × Slice Named × Time × List ReplayState × List Nat) (steps : List (Nat × RunStep)) :
    PR × Slice Named × Time × List ReplayState × List Nat :=
  steps.foldl (fun acc e =>
    let (cur, names, since, befores, unchained) := acc
    let r := applyStep cur e.2 names since
    if e.2.head != "" then
      (r.1, r.2.2, e.2.syncedAt, befores ++ [beforeOf cur names since], if !r.2.1 then unchained ++ [e.1] else unchained)
    else (r.1, r.2.2, since, befores ++ [beforeOf cur names since], unchained)) st

/-- The record `replayRun` replays `run`'s steps from: `pr` at the run's anchor, with what the
anchor remembered of its settled heads, the run's pushes, and no run, each push whose move the
anchor had made spent there. -/
def replayStart (pr : PR) (run : HeadRun) : PR :=
  let at0 := withJudgement pr run.anchor
  let at0 := { at0 with settledHeads := run.settled, pushes := run.pushes, run := none }
  let at0 := { at0 with moves := (items at0.pushes).foldl (fun ms p => (pushedMoves ms p).1) at0.moves }
  { at0 with pushes := unspentPushes at0.pushes at0.moves false }

/-- `replayRun`. -/
def replayRun (pr : PR) : PR :=
  match pr.run with
  | none => pr
  | some run =>
    let live := pr.pushes
    let steps := items run.steps
    let (cur, _, _, befores, unchained) := replaySteps (replayStart pr run, run.names, run.since, [], []) (withIdx steps)
    let cur := if pr.verdict.mergeState != "" && cur.headSHA == pr.headSHA then { cur with verdict := pr.verdict } else cur
    let n := steps.length
    let waiting := (unchained.find? (fun i => decide (i + maxRunSteps ≥ n))).getD n
    let cur :=
      if waiting < n then
        match befores[waiting]? with
        | some b => { cur with run := some { anchor := b.judgement, pushes := b.pushes, names := b.names, since := b.since,
                                              settled := b.settled, steps := some (steps.drop waiting) } }
        | none => cur
      else cur
    { cur with pushes := unspentPushes live cur.moves false }

/-- `runStep`. -/
def runStep (pr : PR) (step : RunStep) : PR :=
  match pr.run with
  | none => pr
  | some run => replayRun { pr with run := some { run with steps := sappend run.steps [step] } }

/-- `withStep`. -/
def withStep (pr : PR) (s : RunStep) : PR :=
  match pr.run with
  | some _ => runStep pr s
  | none => (applyStep pr s none zeroTime).1

/-- `AdvancePullRequestHead`'s first half: with no head run open, the record a head leaves when a
chain of recorded pushes leads to it (`.inl`, done), or the record with a run opened for it
(`.inr`); with a run open, the record as it is (`.inr`). -/
def openRun (pr : PR) (a : Arrival) (head : String) : Sum PR PR :=
  match pr.run with
  | none =>
    let read := arrivalPushes pr a head none
    if (read.chained pr.headSHA head && !read.waits) || pr.headSHA == "" then .inl (advance pr a head none).1
    else .inr { pr with run := some { anchor := judgementOf pr, pushes := pr.pushes, since := pr.headUpdatedAt,
                                      settled := pr.settledHeads } }
  | some _ => .inr pr

/-- `AdvancePullRequestHead`. -/
def advancePullRequestHead (pr : PR) (a : Arrival) (head : String) : PR :=
  match openRun pr a head with
  | .inl done => done
  | .inr pr =>
    let pr := runStep pr { head := head, before := a.before, sender := a.sender, syncedAt := a.clock }
    { pr with pushes := unspentPushes pr.pushes pr.moves true }

/-- `Reopen`. -/
def reopen (pr : PR) (head : String) : PR :=
  let pr := if head != pr.headSHA then advancePullRequestHead pr {} head else pr
  withStep pr { reopened := true }

/-- `NameMove`, with Go's "pr is returned as it was" (the same record, its head run the same
pointer, which the workflow tests to decide whether to write the record) as `none`. -/
def nameMoveChange (pr : PR) (n : Named) : Option PR :=
  match pr.run with
  | none => none
  | some run =>
    if n.before == "" || n.sha == "" || n.sender == "" || n.before == n.sha || !inAGap run n || namedAlready run.names n then none
    else
      let names := items run.names ++ [n]
      some (replayRun { pr with run := some { run with names := some (names.drop (names.length - maxMoves)) } })

/-- `NameMove`. -/
def nameMove (pr : PR) (n : Named) : PR := (nameMoveChange pr n).getD pr

/-- `sameSettlement`. -/
def sameSettlement (a b : Settlement) : Bool :=
  a.head == b.head && a.generation == b.generation && a.snapshot == b.snapshot && items a.checkRuns == items b.checkRuns &&
    items a.failing == items b.failing && items a.cancelled == items b.cancelled && items a.statuses == items b.statuses

/-- `redundantSettlement`. -/
def redundantSettlement (steps : List RunStep) (s : Settlement) : Bool :=
  let rec go : List RunStep → Bool
    | [] => false
    | held :: rest =>
      if held.head != "" || held.reopened then false
      else
        match held.settlement with
        | some h => if sameSettlement h s then true else go rest
        | none => go rest
  go steps.reverse

/-- `JudgementChanged`. -/
def judgementChanged (before after : PR) : Bool :=
  let b := judgementOf before
  let a := judgementOf after
  b.headSHA != a.headSHA || b.checkedHead != a.checkedHead || items b.failing != items a.failing ||
    items b.cancelled != items a.cancelled || b.checkRuns != a.checkRuns || b.generation != a.generation ||
    b.snapshot != a.snapshot || items b.statuses != items a.statuses

/-- `ApplyCheckSettlement`, with Go's return of the record as it was (a redelivery into an open
head run, `redundantSettlement`) as `none`. -/
def applyCheckSettlementChange (pr : PR) (c : Candidate) : Option (PR × Bool) :=
  match pr.run with
  | none => some (settle pr c)
  | some run =>
    let step : Settlement := { head := c.head, checkRuns := c.checkRuns, generation := c.generation, snapshot := c.snapshot,
                               failing := c.failing, cancelled := c.cancelled, statuses := c.statuses }
    if redundantSettlement (items run.steps) step then none
    else
      let replayed := runStep pr { settlement := some step }
      some (replayed, judgementChanged pr replayed)

/-- `ApplyCheckSettlement`. -/
def applyCheckSettlement (pr : PR) (c : Candidate) : PR × Bool := (applyCheckSettlementChange pr c).getD (pr, false)

/-- `ApplyPushDropping`. -/
def applyPushDropping (pr : PR) (push : Push) : PR × Dropped :=
  let pm := pushedMoves pr.moves push
  let pr := { pr with moves := pm.1 }
  let cc := cappedCopies (unspentPushes (some (items pr.pushes ++ [push])) pr.moves false) push
  let unspent := cc.1
  let bp := boundedPushes unspent pr.headSHA
  let gone := bp.2
  let pr := { pr with pushes := bp.1 }
  let dropped : Dropped := { waiting := newestOfKeys unspent gone, repeated := pm.2, copied := cc.2 }
  match pr.run with
  | none => (pr, dropped)
  | some run =>
    let rp := (cappedCopies (withoutKeys (sappend run.pushes [push]) gone) push).1
    let rp := match pm.2 with
      | some r => withoutCopies rp (some [r])
      | none => rp
    (replayRun { pr with run := some { run with pushes := rp } }, dropped)

/-- `ApplyPush`. -/
def applyPush (pr : PR) (push : Push) : PR := (applyPushDropping pr push).1

end Classify
