import Cores.Workflow.Proofs

/-!
# L15: the two-call hand-off's stale-entry fence, put back

Today's rule (L15, INFRA-6532 R12) ran a hand-off in two calls, and a new entry of the role's phase
between them failed the entry fence: a valid passing report behind its role's entry was refused, so
it committed and opened no next step. `report` here is the copy's `report` with that one change: the
behind-entry rule (doc.go rule 8c) refuses every report whose entry differs, the one that answers
for the entry as well. `refutes` shows that `ValidReportAdvances` does not hold of a step over it,
by the concrete L15 case: the tester's pass of entry 1 at the head the record holds, after its
phase was entered again (entry 2) by a move that did not move it back.
-/

namespace Workflow.Faults.L15

def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [] }
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
  if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks r.task
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let mut worker := entry.claim
  let (step, ok) := stepAt t place
  if ok && !ran then
    worker := step.claim
  if worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if !owes s.owed r.claim entry then
      let (step, _) := stepAt t entry.place
      st := owe st EffectOweEntry { claim := r.claim, role := entry.role, task := entry.task, place := entry.place,
                                    phase := step.phase, entry := entry.entry, movedBack := entry.movedBack,
                                    report := default }
    return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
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
    st := (emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeLateReport, task := t.id, place := t.«at»,
        why := lateReportNoticeWords s.issue t.id t.stoppedReason t.«at» r.role r.record r.version } }).2
    return refuseSpent st r "TASK_STOPPED"
      (lateReportWords s.issue t.id t.stoppedReason t.«at» (stepAt t t.«at»).1.role)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  if r.failedTasks.length > 0 && !(current && s.attests && isStepPlace t t.«at») then
    return refuse st 409 "FAILED_TASKS_UNEXPECTED" failedTasksUnexpectedWords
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

  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == t.id && o.place == place && o.role == r.role && o.entry == entry.entry)
    OutcomeAdvanced
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
    return (st.s, st.effects)
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticePullRequestAtOther, task := t.id, place := t.«at»,
          why := pullRequestAtOtherWords t.id s.issue r.commit pr.head } }).2
    else if pr.state == PullRequestOpen || pr.state == PullRequestMerged then
      st := moveOn st ti carried ended
  else if stands == Testing || stands == StepPhase then
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried ended
  else if stands == Reviewing then
    if row.decision == DecisionChangesRequested then
      st := returnWork st ti 0 carried ended
    else if row.decision == DecisionApproved && row.decisionHead == pr.head then
      st := moveOn st ti carried ended
    else
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at»,
          why := reviewStuckWords t.id s.issue row.decision row.decisionHead pr.head } }).2
  return (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [] } (fun o => o.effect == e.effect) OutcomeDelivered
    (st.s, st.effects)
  else (s, [])

open Witness in
/-- Clause 7 fails at the L15 case: the report is valid and passing, and the faulted step leaves the
task at testing instead of moving it to reviewing. -/
theorem refutes : ¬ ValidReportAdvances step := by
  intro h
  have hcase : Valid reentered (tester VerdictPass) ∧ Passing reentered (tester VerdictPass) ∧
      ¬ (Case.task reentered (tester VerdictPass)).«at» + 1 >
        Int64.ofNat (Case.task reentered (tester VerdictPass)).line.length := by
    decide
  have hmoves := ((h reentered 200 (tester VerdictPass)).2.2.2.2.2.2.2.1 hcase.1 hcase.2.1).2 hcase.2.2
  exact absurd hmoves.1 (by decide)

/-- info: 'Workflow.Faults.L15.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.L15
