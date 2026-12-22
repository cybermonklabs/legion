import Cores.Workflow.Step

/-!
# Planted comparison faults: two copies of `Workflow.step`, each with one change

The Go comparison runs each copy against Go's `Step` and must name the first event that differs
and the field. Each copy repeats only the definitions its change passes through and calls the
original's definitions for the rest.

- `stepMovedAt`: a taken report leaves `movedAt` as it was (one state field): `reportMovedAt` is
  `report` without its write of `movedAt`.
- `stepMovedBack`: an `owe_task` effect of a return carries `movedBack := false` (one effect field).
  `enterReadyMovedBack` changes that field while the run keeps `movedBack`, including after an agent wait.
-/

namespace Workflow.Faults.Compare

private def reportWith (writeMovedAt checkPlacement : Bool)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping)
    (rework : Stepping → Nat → Int64 → Handoff → String → Notice → StepRecord → Stepping)
    (round : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Int64 → Stepping)
    (finish : Stepping → Stepping) (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
  let place := rolePlace t r.role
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
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s.tasks entry.task entry.place then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  let rerun := stands == Merging && t.state == TaskRunning && place != t.«at» && t.reruns.head? == some place && ran &&
    entry.given
  if checkPlacement && !rerun && reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands || rerun
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  let lateReview := current && lateReviewReport s t row entry r
  let decides := reviews && current && !lateReview
  if let some (status, code, words) := reviewAdmission reviews ran decides row entry r then
    return refuse st status code words
  if r.returnTo > 0 then
    let site := reportReturnSite t place rerun reviews current r
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  if let some (code, words) := reviewBasisRefusal decides s.pullRequest entry r then
    return refuse st 409 code words
  row := Workflow.reviewRow decides row entry r
  let decision := row.decision
  let attestingPlace := if rerun then place else t.«at»
  let (kept, code, words) := attestationOfAt s t row entry r attestingPlace current lateReview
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

  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  row := if decides then reviewedHead s row entry r else row
  st := { st with s.linked := completionLinked decides s.linked t entry decision,
                  s.pullRequest := completionPull decides s.pullRequest t.id r }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && s.pullRequest.task == t.id && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  if writeMovedAt then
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
    return settleStep st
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
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  let phase := if rerun then (stepAt t place).1.phase else stands
  let (ended, worked) := endingOf s (if rerun then { t with «at» := place } else t) phase row entry
  let pr := s.pullRequest
  let answeredRound := if phase == Reviewing then t.round else 0
  if phase == Planning || phase == Retro then
    st := if rerun then rerunPassed st ti place worked else move st ti carried ended worked
  else if phase == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
    else if appliesImplementation pr then
      st := move st ti carried ended worked
  else if phase == Testing || phase == StepPhase then
    if r.verdict == VerdictPass then
      st := if rerun then rerunPassed st ti place worked else move st ti carried ended worked
    else if r.verdict == VerdictFail then
      if rerun && onMain t then
        st := rerunPassed st ti place worked
      else
        if rerun then
          st := clearReruns st ti
        st := rework st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    st := round (clearRound st ti).2 ti row byCompletion «at» carried ended worked r.returnTo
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
  st := finish st
  if answeredRound != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := ObligationRound, subject := roundSubject s.issue t.id,
                 episode := answeredRound, outcome := Core.Answered } }).2
  return (st.s, st.effects)
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := finish st
    (st.s, st.effects)

def reportMovedAt : State → Core.Time → Report → State × List Effect :=
  reportWith false true moveOn returnWork (fun st ti row by_ at_ c n w rt => settleRound st ti row by_ at_ c n w rt)
    settleAttestations

def stepMovedAt (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportMovedAt s e.«at» e.report
  else step s e

/-- The report with the placement fence omitted. -/
def stepWithoutPlacement (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then
    reportWith true false moveOn returnWork (fun st ti row by_ at_ c n w rt => settleRound st ti row by_ at_ c n w rt)
      settleAttestations s e.«at» e.report
  else step s e

def enterReadyMovedBack (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := mootAgentTask st t.id Core.EntrySuperseded
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  if step.phase == Merging && takesMergeNow st.s t then
    return takeMerge st t step claim ended
  if step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase then
    return tellEnded st ended
  let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
  st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                    claim, entry, movedBack, given := true } }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  st := owe st EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := false,
    report := carried, reason, failed, fromAgentWait := fromAgent }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && onMainByOwnPullRequest t then
    let effect : Effect := { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := t.pullRepo, number := t.pullNumber } }
    st := (emit st effect).2
  return st

def enterMovedBack (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried reason ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let ti := (taskIndex st.s.tasks t.id).1
  let t := st.s.tasks.getD ti default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  let (prepared, ready) := if step.phase == Merging then prepareDeferredApprovalRerun st ti t else (t, st)
  return afterEntry (enterReadyMovedBack ready prepared step claim movedBack carried reason ended false default) prepared step

def moveOnMovedBackWithApproval (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (approvedHead : String) (approvedPull : Int64) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if approvedHead != "" then
    st := (emit st { (default : Effect) with
      kind := EffectBindApproval
      bind := { task := t.id, head := approvedHead, entry := worked.entry, pullRequest := approvedPull } }).2
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enterMovedBack st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def moveOnMovedBack (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
  moveOnMovedBackWithApproval st ti carried ended worked "" 0

def returnAttestedMovedBack (st : Stepping) (ti : Nat) (carried : Handoff) (reason : String) : Bool × Stepping :=
    Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  let reviewBody := if carried == (default : Handoff) then reason else row.decision.body
  for id in failed do
    let (ii, _) := taskIndex st.s.tasks id
    let mut input := st.s.tasks.getD ii default
    let place := lastImplementation input
    if !revocable input || place == 0 then
      continue
    let why : FailedInput := { task := t.id, place := t.«at», input := id, head := input.passedHead,
                               reviewHead := row.decision.head, reviewBody }
    st := leftFrom st input place
    input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1, reruns := [] }
    st := { st with s.tasks := putTask st.s.tasks ii input }
    let owed := st.effects.length
    st := enterMovedBack st input true carried "" default
    st := { st with effects := oweFailedFrom st.effects owed id why }
    for e in (st.effects.drop owed).reverse do
      if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
        if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
        break
  return (true, st)

def returnWorkMovedBack (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttestedMovedBack st ti carried reason
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let target := returnPlace t returnTo
  if target == 0 then
    return st
  st := leftFrom st t target
  t := { t with wait := "", state := TaskRunning }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enterMovedBack st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def settleRoundMovedBack (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) (returnTo : Int64) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOnMovedBack told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other by_) ti by_
    if reviewRerun t then
      st := clearReruns st ti
    return returnWorkMovedBack st ti returnTo carried r.body ended worked
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    if reviewRerun t then
      return rerunPassed st ti row.place worked
    return moveOnMovedBackWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

def settlePassMovedBack (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 then
      continue
    let rejected := waitingReviewRejected settled.evidence step.phase t row
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let approved := reviewAttestationApproved step.phase row entry ran
    if step.phase == Reviewing && !onMain t &&
        (!reviewAttestationStands settled.pullRequest t row || !approved) then
      continue
    if step.phase == Merging && !t.reruns.isEmpty then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOnMovedBackWithApproval st ti
      { word, version := row.version, role := row.role, session := row.session, head := row.commit,
        verdict := row.verdict, summary := row.summary, body := row.report } ended worked
      (settledApprovalHead approved row entry) entry.pullRequest
  return st

def settleRoundsMovedBack : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePassMovedBack st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else settleRoundsMovedBack fuel next

def settleAttestationsMovedBack (st : Stepping) : Stepping :=
  settleRoundsMovedBack (st.s.tasks.length + 1) st

def pullRequestEventMovedBack (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := gatePull s.pullRequest p }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  if standing (s.tasks.getD ti default) != Implementing then
    st := tellMerger st ti
    return (st.s, st.effects)
  let t := s.tasks.getD ti default
  if stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := moveOnMovedBack { st with s.movedAt := «at» } ti
          { word, version := row.version, role := row.role, session := row.session, head := row.commit,
            verdict := row.verdict, summary := row.summary, body := row.report } ended worked
        let updated := st.s.tasks.getD ti default
        let head := mainHead t pr
        let next := { updated with
          passedHead := head, passedHeadOnMain := updated.passedHeadOnMain && head == updated.passedHead }
        st := { st with s.tasks := putTask st.s.tasks ti next }
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnMovedBack st ti { word, version := row.version, role := row.role, session := row.session,
                                    head := row.commit, verdict := row.verdict, summary := row.summary,
                                    body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

def reportMovedBack : State → Core.Time → Report → State × List Effect :=
  reportWith true true moveOnMovedBack returnWorkMovedBack settleRoundMovedBack settleAttestationsMovedBack

def startPassMovedBack (st : Stepping) (generation : Int64) (point : Option WorkPoint) : Stepping := Id.run do
  let mut st := st
  let mut i := 0
  for _ in st.s.agentWaiters do
    let w := st.s.agentWaiters.getD i default
    let wrongPoint := point.any fun p => p.episode != w.episode || p.subject != agentWaitSubject st.s.issue w
    if w.episode == 0 || w.generation != generation || invalidAgentWait st.s w != "" || wrongPoint ||
        !agentWaitReady st.s i then
      i := i + 1
      continue
    let (ti, _) := taskIndex st.s.tasks w.task
    let t := st.s.tasks.getD ti default
    let rerun := rerunWaits t w.place
    let step := (stepAt t (if rerun then w.place else t.«at»)).1
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                 outcome := Core.Started } }).2
    st := removeAgentWait st i
    if rerun then
      let st' := enterReadyMovedBack st { t with «at» := w.place } step w.claim w.start.movedBack w.start.report
        w.start.reason default true w.start.failed
      st := { st' with s.tasks := st.s.tasks }
      continue
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (holds, st') := holdsStart st t w.start.movedBack w.start.report w.start.reason default
    st := st'
    if holds then
      st := rememberHeldRetroAgent st t.id
      continue
    let t := st.s.tasks.getD ti default
    st := enterReadyMovedBack st t step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
  return st

def startPassesMovedBack (generation : Int64) (point : Option WorkPoint) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let st' := startPassMovedBack st generation point
    if freesAgent st.s st'.s && st'.s.agentWaiters.length < st.s.agentWaiters.length then
      startPassesMovedBack generation point fuel st'
    else st'
def agentAvailableMovedBack (s : State) (at_ : Core.Time) (generation : Int64)
    (point : Option WorkPoint) : State × List Effect := Id.run do
  if generation != s.generation then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if point.isNone then
    let mut i := 0
    for _ in s.agentWaiters do
      let w := st.s.agentWaiters.getD i default
      if w.episode != 0 then
        let by_ := invalidAgentWait st.s w
        if by_ != "" then
          st := mootAgentWait st i by_
          continue
      i := i + 1
  if st.s.lingers then return (st.s, st.effects)

  st := startPassesMovedBack generation point (st.s.agentWaiters.length + 1) st
  return (st.s, st.effects)

def stepMovedBack (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportMovedBack s e.«at» e.report
  else if e.kind == EventPullRequest then
    if e.pullRequest.cause == "" then pullRequestEventMovedBack s e.«at» e.pullRequest else step s e
  else if e.kind == EventAgentAvailable then agentAvailableMovedBack s e.«at» e.agentGeneration none
  else if e.kind == EventWorkPoint && e.point.kind == "start" then
    agentAvailableMovedBack s e.«at» s.generation (some e.point)
  else step s e

end Workflow.Faults.Compare
