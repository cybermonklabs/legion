import Cores.Workflow.Proofs
import Cores.Workflow.C5

/-!
# L15: today's two-call hand-off, put back

Today's rule (L15, INFRA-6532 R12) is the two-call hand-off on `origin/main` (d6f876b1): the worker's report (call 1,
`api/handoff.go:393`) and the engine's completion (call 2, `workflow/engine.go:1681-1708`) each judge the entry
fence. Call 2 judges it against the step's own row as it stands when the completion applies:
`row := e.stepRowOn(ctx, tx, *issue, s.walk, fact.Role)` (`engine.go:1681`), `record.RoleRowAt` on the completion's own
task, which for a task of a plan is `StepRowOf(rows, role, task, place)` (`record/phase_rows.go:34-46,74-89`): "each
step a role runs keeps a row of its own" (`phase_rows.go:18`). Then
`intake.EntryFence(*issue, fact.Role, fact.Entry, row.Entry, row.EntryMovedBack, fact.Commit, pr, nil)`
(`engine.go:1706`), refused unspent with nothing owed. A move that enters the step again between the two calls raises
that row's entry, so the completion of the report call 1 recorded is refused, and its worker is owed nothing.

`report` here is the copy's `report` with that one change: its behind-entry branch (doc.go rule 8) is `origin/main`'s
`EntryFence` (`intake/facts.go:3499-3519`, with `BehindEntryClause` at `intake/facts.go:3585` and
`record.EntriesDiffer` at `record/record.go:5715-5717`), copied branch for branch, with `pending = nil` and `current`
the step's own row: the run of the report's role at its own task and place (the copy's `entry`), and `movedBack` that
run's. Its refusal is `StaleEntry`'s, unspent, and owes nothing, as call 2's does, where doc.go rule 8c owes the
entry's task to the claim again. `step` is the copy's `step` with this `report`.

`refutes` shows that `ValidReportAdvances` does not hold of it, by the concrete L15 case `reentered`: task `a`'s
tester reports its entry 1 at a commit the pull request does not hold, after a move entered its step again at entry
2 (the race between the two calls). Clause 5b owes the entry's task to the tester again; the faulted step owes
nothing.
-/

namespace Workflow.Faults.L15

def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return servesNoRun st (s.tasks.getD ti default) r
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := reportPlace s t r
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let reviews := effectiveReview t place entry r
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  -- L15: origin/main's `EntryFence` (intake/facts.go:3499-3519), judged at the completion against the step's own
  -- row (engine.go:1681,1706): `current` is the entry of the role's run at the report's own task and place,
  -- `movedBack` that run's, `pending` nil; refused unspent, and nothing owed.
  -- `record.EntriesDiffer(entry, current)` (record/record.go:5715-5717).
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    -- `if !issue.RunsAt(p, role) { return NotCurrentPhase(role, p, issue.Key) }`
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    -- `if entry > current { return &Refusal{Status: 409, Code: StaleEntryCode, ...unraisedEntry...} }`
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    -- `_, _, recordBacked := phase.Handoff(p)`; `BehindEntryClause(recordBacked, commit, pr, movedBack)`
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    -- `if clause != "" { return StaleEntry(issue.Key, role, p, current, entry, pending, clause) }`
    if clause != "" then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  -- S3 (LEGION, 2026-12-17 23:31Z, point 2): the report of a stale step that runs again in place while its task stands
  -- at its merge is taken at its own place.
  let rerun := stands == Merging && t.state == TaskRunning && place != t.«at» && t.reruns.head? == some place && ran &&
    entry.given
  if !rerun && reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands || rerun
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  let lateReview := current && lateReviewReport s t row entry r
  let decides := reviews && current && !lateReview
  if let some (status, code, words) := reviewAdmission reviews ran decides
      (!rerun || rerunEntryRaised s t place entry) row entry r then
    return refuse st status code words
  if r.returnTo > 0 then
<<<<<<< HEAD
    let words := returnRefusal s.issue t (reportReturnSite t place rerun reviews current r) reported r.returnTo
||||||| merged common ancestors
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
=======
    let words := returnRefusal s.issue t place reported r.returnTo
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  if let some (code, words) := reviewBasisRefusal decides t rerun s.pullRequest entry r then
    return refuse st 409 code words
  if decides then
    row := { row with decision := reviewDecision row.decision entry r }
  let (kept, code, words) := attestationOfAt s t row entry r (if rerun then place else t.«at») current lateReview
  if code != "" then
    return refuse st 409 code words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

<<<<<<< HEAD
  row := { row with reviews := reviewHistory s t row r.role }
||||||| merged common ancestors
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
=======
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if decides then
    row := reviewedHead s row entry r
    st := { st with s.linked := recordLinkedCompletion st.s t entry row.decision }
    let pr := st.s.pullRequest
    if pr.state != "" && pr.task == t.id && pr.head == r.commit then
      if r.verdict == VerdictPass then
        st := { st with s.pullRequest.approval := { yes := true, head := r.commit } }
      else
        st := { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := "the reviewer requested changes" }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && s.pullRequest.task == t.id && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return Workflow.report.settleStep st
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report,
                             record := row.record }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return Workflow.report.settleStep st
  let phase := if rerun then (stepAt t place).1.phase else stands
  let (ended, worked) := endingOf s (if rerun then { t with «at» := place } else t) phase row entry
  let pr := s.pullRequest
<<<<<<< HEAD
  let mut answeredRound : Core.EffectID := 0
  if phase == Planning || phase == Retro then
    st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
  else if phase == Implementing then
||||||| merged common ancestors
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
=======
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if implementationCompletion t stands r.verdict then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
<<<<<<< HEAD
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
||||||| merged common ancestors
      st := tellPullRequestAtAnotherHead st t r.commit pr
=======
      st := tellPullRequestAtAnotherHead st t row pr
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
<<<<<<< HEAD
  else if phase == Testing || phase == StepPhase then
||||||| merged common ancestors
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
=======
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.verdict == VerdictPass then
      st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      if rerun && onMain t then
        st := rerunPassed st ti place worked
      else
        if rerun then
          st := clearReruns st ti
        st := returnWork st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    let (episode, st') := clearRound st ti
    answeredRound := episode
    st := settleRound st' ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := pr.repo, number := pr.number } }).2
  st := settleAttestations st
  -- The prior round episode stays open in the table until the other effects, a next round's open included, are applied:
  -- its `answered` close is the report's last effect (Go `core/workflow/step.go:293-299` at c2101c3a).
  if answeredRound != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := "round", subject := roundSubject s.issue t.id, episode := answeredRound,
                 outcome := Core.Answered } }).2
  return (st.s, st.effects)

/-- The copy's `step` over the faulted `report`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report else Workflow.step s e

/-- The report of the L15 case: task `a`'s tester passes its entry 1 at commit `h1`, which the pull request does not
hold, after a move entered its step again at entry 2 (`Witness.reentered`). -/
def lateTester : Report := { Witness.tester VerdictPass with commit := "h1" }

open Witness in
/-- Clause 5b fails at the L15 case: the report is behind the entry of its own step, which the copy answers by owing
the entry's task to the tester again (doc.go rule 8c); the faulted step refuses it and owes nothing. -/
theorem refutes : ¬ ValidReportAdvances step := by
  intro h
  have hcase : StaleEntryBehind reentered lateTester ∧
      runsFreeAt reentered.tasks (Case.entry reentered lateTester).task (Case.entry reentered lateTester).place =
        true ∧
      owes reentered.owed lateTester.claim (Case.entry reentered lateTester) = false := by
    decide
  have h5 := ((h.at reentered 200 lateTester).2.2.2.2.2.2.2.2.1 hcase.1).2.1 hcase.2.1 hcase.2.2
  have howed := congrArg State.owed h5.1
  exact absurd howed (by decide +kernel)

/-- The faulted step refuses the L15 case and owes nothing; the copy refuses it and owes the entry's task again. -/
theorem refuses_without_owe :
    (step Witness.reentered (NewReport 200 lateTester)).2.map (·.kind) = [EffectRefuse] ∧
    (step Witness.reentered (NewReport 200 lateTester)).2.map (·.refuse.code) = ["HANDOFF_STALE_ENTRY"] ∧
    (Workflow.step Witness.reentered (NewReport 200 lateTester)).2.map (·.kind) =
      [EffectOweEntry, EffectOpen, EffectRefuse] := by
  decide +kernel

/-- Off the report, the faulted step is the copy: a hand-off whose agent is busy holds its start under both, and a
free one owes it under both. -/
theorem other_events_kept :
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    (step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectOweTask, EffectOpen] := by
  decide +kernel

/-- info: 'Workflow.Faults.L15.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.L15.refuses_without_owe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refuses_without_owe
/-- info: 'Workflow.Faults.L15.other_events_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_events_kept

end Workflow.Faults.L15
