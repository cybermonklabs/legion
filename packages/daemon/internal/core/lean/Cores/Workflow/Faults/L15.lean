import Cores.Workflow.Proofs

/-!
# L15: today's two-call hand-off, put back

Today's rule (L15, INFRA-6532 R12) is the two-call hand-off on `origin/main`: the worker's report
(call 1, `api/handoff.go:393`) and the engine's completion (call 2, `workflow/engine.go:1703`) each
judge the entry fence, and call 2 judges it against the role's phases row as it stands when the
completion applies: `intake.EntryFence(*issue, fact.Role, fact.Entry, row.Entry, row.EntryMovedBack,
fact.Commit, pr, nil)`, refused unspent. The row's entry is the role's, one per issue, so an entry
of the role raised between the two calls — by another task's step of the same role among them —
refuses the completion, and the report the first call recorded opens no next step.

`report` here is the copy's `report` with that one change: its behind-entry branch (doc.go rule 8)
is `origin/main`'s `EntryFence` (`intake/facts.go:3502-3519`, with `BehindEntryClause` at
`intake/facts.go:3588-3612` and `record.EntriesDiffer` at `record/record.go:5715-5717`), copied
branch for branch, with `pending = nil` and `current` the role's entry when the completion applies:
the role's run of its highest entry on the issue (`roleEntryRun`, Go's `roleEntryRun`), and
`movedBack` that run's. Its refusal is `StaleEntry`'s, unspent, and owes nothing, as call 2's does.

`refutes` shows that `ValidReportAdvances` does not hold of a step over it, by the concrete L15 case
`twoTesters`: task `a`'s tester passes its own entry 1 at the head the record holds, while task `b`'s
tester step raised the role's entry to 2 by a move back.
-/

namespace Workflow.Faults.L15

def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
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
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  -- L15: origin/main's `EntryFence` (intake/facts.go:3502-3519), judged at the completion against the
  -- role's phases row: `current` is the role's entry, `movedBack` that entry's, `pending` nil.
  let (roleRun, _) := roleEntryRun s.runs r.role
  -- `record.EntriesDiffer(entry, current)` (record/record.go:5715-5717).
  if r.entry != 0 && roleRun.entry != 0 && r.entry != roleRun.entry then
    -- `if !issue.RunsAt(p, role) { return NotCurrentPhase(role, p, issue.Key) }`
    if !runsAt s.tasks stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    -- `if entry > current { return &Refusal{Status: 409, Code: StaleEntryCode, ...unraisedEntry...} }`
    else if r.entry > roleRun.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands roleRun.entry r.entry)
    -- `_, _, recordBacked := phase.Handoff(p)`; `BehindEntryClause(recordBacked, commit, pr, movedBack)`
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head roleRun.movedBack
    -- `if clause != "" { return StaleEntry(issue.Key, role, p, current, entry, pending, clause) }`
    if clause != "" then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands roleRun.entry r.entry clause)
  let reported := reportedPhase s r stands
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
  let mut late := false
  if !current then
    let left := leftItsPhase s t row entry r
    late := !left && t.state == TaskStopped && stoodAt t == reported && stepOfRole t r.role == t.«at» &&
      isStepPlace t t.«at» && ranUnreported row entry r.claim
    if !left && !late then
      return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if late then
    return refuseSpent st r "TASK_STOPPED"
      (lateReportWords s.issue t.id t.stoppedReason t.«at» (stepAt t t.«at»).1.role)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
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

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && technicalReadOwed s t row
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
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return Workflow.report.settleStep st
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if letsImplementationMove pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" (stands == StepPhase && reviewFails t) ended worked
  else if stands == Reviewing then
    st := settleRound st ti row before «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return Workflow.report.settleStep st

/-- The copy's `step` over the faulted `report`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else (s, [])

/-- Task `a` at testing, its tester's run of entry 1; task `b`, whose tester step raised the role's entry to 2 by a
move back. -/
def twoTesters : State :=
  { Witness.at_ 3 with
    tasks := (Witness.at_ 3).tasks ++
      [{ (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [Witness.stepOf Testing Tester "t"] }],
    runs := (Witness.at_ 3).runs ++ [{ Witness.run 1 Tester "t" 2 with task := "b", movedBack := true }] }

open Witness in
/-- Clause 7 fails at the L15 case: `a`'s tester passes its own entry, valid and passing for the copy, and the faulted
step refuses it against the role's entry 2, leaving `a` at testing where clause 7 has it at reviewing. -/
theorem refutes : ¬ ValidReportAdvances step := by
  intro h
  have hcase : Valid twoTesters (tester VerdictPass) ∧ twoTesters.attests = false ∧
      Passing twoTesters 200 (tester VerdictPass) ∧
      ¬ (Case.task twoTesters (tester VerdictPass)).«at» + 1 >
        Int64.ofNat (Case.task twoTesters (tester VerdictPass)).line.length := by
    decide
  have h7 := (((h twoTesters 200 (tester VerdictPass) (by decide +kernel)).2.2.2.2.2.2.2.2.2.2.2.2.1 hcase.1 hcase.2.2.1).1
    hcase.2.1).2.2.2 hcase.2.2.2 (by decide)
  have hentry := h7.2.2.2.2.2.2 (by decide) (by decide) (by decide) (by decide) (by decide) (by decide)
  obtain ⟨⟨last, hs⟩, _, _, _⟩ := hentry
  have htasks := congrArg State.tasks hs
  dsimp only at htasks
  exact absurd htasks (by decide +kernel)

/-- The faulted step refuses the case with the role's entry; the copy takes it and moves `a` on. -/
theorem refuses_the_valid_pass :
    (step twoTesters (NewReport 200 (Witness.tester VerdictPass))).2.map (·.refuse.code) = ["HANDOFF_STALE_ENTRY"] ∧
    ((Workflow.step twoTesters (NewReport 200 (Witness.tester VerdictPass))).1.tasks.map (·.«at»)) = [4, 1] := by
  decide

/-- info: 'Workflow.Faults.L15.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.L15.refuses_the_valid_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refuses_the_valid_pass

end Workflow.Faults.L15
