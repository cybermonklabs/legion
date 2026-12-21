import Cores.Workflow.Proofs

/-! The pre-write row and the join flag are loader inputs, not fields of a GitHub event. -/
namespace Workflow.Witnesses.TechnicalRead

open Workflow

private def pr : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, repo := "acme/widgets", number := 42, head := "h2" }

private def before : State := { (default : State) with pullRequest := pr }

private def observed (cause head : String) : PullRequestEvent :=
  { (default : PullRequestEvent) with cause, pullRequest := { pr with head } }

/-- Comparing with the already-written row misses a reopen at the same head. -/
theorem reopens_from_before_row :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "closed"⟩ } 200 (observed CauseOpened "h2") = true ∧
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseOpened "h2") = false := by
  decide +kernel

/-- Comparing with the already-written head misses a new synchronization. -/
theorem synchronizes_from_before_row :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h1", "open"⟩ } 200 (observed CauseSynchronized "h2") = true ∧
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseSynchronized "h2") = false := by
  decide +kernel

/-- A settled head can be newer than the head the locked row holds. -/
theorem settled_head_not_yet_recorded :
    readPullRequestMergeState
      { before with pullRequestBefore := ⟨"h2", "open"⟩ } 200 (observed CauseChecks "h3") = true := by
  decide +kernel

private def serial : Task :=
  { (default : Task) with «at» := 1, state := TaskRunning, line :=
    [{ (default : LineStep) with phase := Reviewing, role := Reviewer },
     { (default : LineStep) with phase := Testing, role := Tester }] }

/-- Only a serial review stands here. Ignoring the stored join flag makes the second case stand too. -/
theorem joined_review_lead_does_not_stand :
    roundStands serial = true ∧
    roundStands { serial with line := serial.line.set 1 { serial.line.getD 1 default with together := true } } = false := by
  decide +kernel

/-- A dismissal does not erase same-head marks, and a decision on a newer head cannot inherit them. -/
theorem merge_wait_marks_follow_the_deciding_head :
    let kept : ReviewDecision := { (default : ReviewDecision) with
      toldHead := "h2", toldState := "blocked", told := [⟨"blocked", "checks"⟩], stuck := ["undecided@h2"] }
    let same := withToldOf { (default : ReviewDecision) with head := "h2" } kept
    let newer := withToldOf { (default : ReviewDecision) with head := "h3" } kept
    same.toldHead = "h2" ∧ same.toldState = "blocked" ∧ same.told = kept.told ∧
    newer.toldHead = "" ∧ newer.toldState = "" ∧ newer.told = [] ∧ newer.stuck = kept.stuck := by
  decide +kernel
private def usingPostWriteRow (s : State) (p : PullRequestEvent) : Bool :=
  readPullRequestMergeState { s with pullRequestBefore := ⟨p.pullRequest.head, p.pullRequest.state⟩ } 200 p

/-- The after-write plant suppresses both reads; a same-head synchronization remains quiet. -/
theorem after_write_snapshot_plant :
    let reopening := observed CauseOpened "h2"
    let changing := observed CauseSynchronized "h2"
    let closed := { before with pullRequestBefore := ⟨"h2", "closed"⟩ }
    let oldHead := { before with pullRequestBefore := ⟨"h1", "open"⟩ }
    let sameHead := { before with pullRequestBefore := ⟨"h2", "open"⟩ }
    readPullRequestMergeState closed 200 reopening ≠ usingPostWriteRow closed reopening ∧
    readPullRequestMergeState oldHead 200 changing ≠ usingPostWriteRow oldHead changing ∧
    readPullRequestMergeState sameHead 200 changing = usingPostWriteRow sameHead changing := by
  decide +kernel

private def withoutJoinFlag (t : Task) : Bool :=
  roundStands { t with line := t.line.map fun s => { s with together := false } }

/-- Omitting the join flag admits the joined lead and leaves the serial control unchanged. -/
theorem missing_join_flag_plant :
    let joined := { serial with line := serial.line.set 1 { serial.line.getD 1 default with together := true } }
    roundStands joined ≠ withoutJoinFlag joined ∧ roundStands serial = withoutJoinFlag serial := by
  decide +kernel


private def plainFact : Event :=
  NewPullRequest 200 { (observed "" "h2") with task := "gone" }

private def orphan : WorkPoint := ⟨ObligationTechnicalRead, "LEG-7/gone/1/technical-read", 7⟩

private def orphaned : State := { before with issue := "LEG-7", technicalReads := [orphan] }

/-- The implementing gate has nothing to do for a gone task, but the composed table still has its
work-only episode. Skipping reconciliation strands it. The no-wait control is unchanged. -/
theorem cause_empty_reconciliation_plant :
    let good := step orphaned plainFact
    let mutant := stepEvent orphaned plainFact
    good.1.technicalReads = [] ∧ good.2.map (·.moot.episode) = [7] ∧
    mutant.1.technicalReads = [orphan] ∧ mutant.2 = [] ∧
    step before plainFact = stepEvent before plainFact := by
  decide +kernel

private def reporting : State :=
  let line : List LineStep := [
    { (default : LineStep) with phase := Implementing, role := Implementer, implements := true },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer" },
    { (default : LineStep) with phase := Merging, role := Merger }]
  let run : Run := { (default : Run) with
    task := "a", place := 2, role := Reviewer, claim := "LEG-7/reviewer", entry := 1, given := true }
  { before with
    issue := "LEG-7", tree := "LEG-7", owner := "LEG-7/architect", generation := 3,
    pullRequest := { pr with mergeState := MergeStateClean, conflictingHead := "h2" },
    tasks := [{ serial with id := "a", «at» := 2, line }], runs := [run] }

private def reportAtConflict : Event :=
  NewReport 200 { (default : Report) with
    key := "reviewer-1", claim := "LEG-7/reviewer", task := "a", role := Reviewer, generation := 3,
    serving := 3, entry := 1, commit := "h2", body := "{}", record := "rec", version := 1, session := "s" }

private def readBeforeOpen (effects : List Effect) : List Effect :=
  match effects with
  | first :: second :: rest =>
    if first.kind == EffectOpen && second.kind == EffectReadMergeState then second :: first :: rest else effects
  | _ => effects

/-- The emitted open establishes the exact episode before its read can be performed. Reversing
them changes the output; a report without a conflict is unchanged by the plant. -/
theorem read_before_open_plant :
    let out := step reporting reportAtConflict
    let quiet := (step { reporting with pullRequest := pr } reportAtConflict).2
    out.2.map (·.kind) = [EffectOpen, EffectReadMergeState] ∧
    out.2.map (·.kind) ≠ (readBeforeOpen out.2).map (·.kind) ∧
    (out.1.rows.headD default).decision.deferred.episode = (out.2.headD default).id ∧
    quiet = readBeforeOpen quiet := by
  decide +kernel

private def moveLastCloseFirst (effects : List Effect) : List Effect :=
  match effects.reverse with
  | last :: rest =>
    if last.kind == EffectClose && last.close.kind == "round" then last :: rest.reverse else effects
  | [] => []

/-- The review report opens a work-only episode after ordinary settlement. The old settlement
equation omits the open and read; the new equation includes both. -/
theorem report_tail_is_not_plain_settle :
    let r := reportAtConflict.report
    let st := afterTaken reporting 200 r
    let out := step reporting reportAtConflict
    out = finishTaken reporting 200 r st ∧
    out ≠ ((settleAttestations st).s, (settleAttestations st).effects) ∧
    out.2.map (·.kind) = [EffectOpen, EffectReadMergeState] := by
  decide +kernel

theorem ordinary_round_close_is_last_plant :
    let active := { reporting with lastEffect := 7, tasks := reporting.tasks.map fun t => {t with round := 7} }
    let effects := (step active reportAtConflict).2
    let control := (step reporting reportAtConflict).2
    effects.map (·.kind) = [EffectOpen, EffectReadMergeState, EffectClose] ∧
    (effects.getLast?.map (·.close.episode)) = some 7 ∧
    moveLastCloseFirst effects ≠ effects ∧ moveLastCloseFirst control = control := by
  decide +kernel

private def reachingReview (state : TaskState) : Stepping :=
  let row : Row := { (default : Row) with
    task := "a", place := 2, role := Reviewer, commit := "h2",
    decision.state := DecisionApproved, decision.head := "h2" }
  let s := { reporting with pullRequest := pr, tasks := reporting.tasks.map fun t => { t with state }, rows := [row] }
  { s, effects := [], «at» := 200 }

/-- A task can keep the review place after passing. The old place-only guard would ask again. -/
theorem passed_review_read_plant :
    let running := reachingReview TaskRunning
    let passed := reachingReview TaskPassed
    let planted := { passed with s.tasks := passed.s.tasks.map fun t => { t with state := TaskRunning } }
    (readAfterReviewReport running "a").effects.map (·.kind) = [EffectReadMergeState] ∧
    (readAfterReviewReport passed "a").effects = [] ∧
    (readAfterReviewReport planted "a").effects = (readAfterReviewReport running "a").effects := by
  decide +kernel

end Workflow.Witnesses.TechnicalRead
