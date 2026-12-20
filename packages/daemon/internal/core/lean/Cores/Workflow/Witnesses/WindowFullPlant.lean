import Cores.Workflow.Step

/-!
# The two plants of the window, as copies of the whole step

The copy's step reads the merge's gate (`mergeAttested`) only through `passAttested`, and the rejoin of an attester
(`rejoinAttester`) only in `settlePass`, `rerunStep` and `returnLacking`. Every function on the way from `step` to those
calls is copied here over a gate `gate` and a rejoin `rejoin`, word for word but the two names. Over the copy's gate and
rejoin the copies are the copy's functions (`stepP_copy`), so each plant changes exactly the one function it names.

* Plant G, `oldGate`: the gate holds the merge only for another task not finished (`!inputDone`), not for a done
  attester whose own evidence is stale (`gateInputBlocked`'s second disjunct).
* Plant R, `oldRejoin`: the rejoin has no guard on a task that verifies.
-/

namespace Workflow.Witnesses.WindowFullPlant

open Workflow

/-! ## The gate and the rejoin, each over the one rule it plants -/

/-- `mergeAttested` with its test of another task as `blocked`. -/
def gateWith (blocked : State → Task → Bool) (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := if onMain t then st else queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && blocked st.s u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t)), st)

theorem gateWith_copy : gateWith gateInputBlocked = mergeAttested := rfl

/-- Plant G: the gate holds the merge only for another task that is not finished. -/
def oldGate : Stepping → Nat → Bool × Stepping := gateWith fun _ u => !inputDone u

/-- `rejoinAttester`, its guard on a task that verifies (the hold, `waitVerifying`) read only where `guarded`. -/
def rejoinWith (guarded : Bool) (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  if guarded && aTaskVerifies st.s.tasks then
    return waitVerifying st ti
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

theorem rejoinWith_copy : rejoinWith true = rejoinAttester := rfl

/-- Plant R: the rejoin with no guard on a task that verifies. -/
def oldRejoin : Stepping → Nat → Stepping := rejoinWith false

/-! ## The step over a gate and a rejoin -/

/-- A merge's gate, as `mergeAttested`. -/
abbrev PlantGate := Stepping → Nat → Bool × Stepping

/-- A rejoin of an attester, as `rejoinAttester`. -/
abbrev PlantRejoin := Stepping → Nat → Stepping

def passAttestedP (gate : PlantGate) (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := gate st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def moveOnP (gate : PlantGate) (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttestedP gate st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def settleRoundP (gate : PlantGate) (st : Stepping) (ti : Nat) (row : Row) (before : Round) («at» : Core.Time)
    (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return openRound (tellRejection st t row r.other) ti worked
    return returnWork st ti 0 carried r.body ended worked
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return openRound st ti worked
    return moveOnP gate st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return openRound (tellStuckMergeState st t row r) ti worked
    return openRound (stuckRound st t row before r) ti worked
  return openRound st ti worked

def settlePassP (gate : PlantGate) (rejoin : PlantRejoin) (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        (!joinedCurrent settled.tasks t || t.state == TaskPassed && ownEvidenceStale settled t) && t.«at» != 0 then
      st := rejoin st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoin st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOnP gate st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                               verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

def rerunStepP (rejoin : PlantRejoin) (s0 : State) (st : Stepping) (t : Task) : Stepping :=
  if rerunsDone s0 t then rejoin st (taskIndex st.s.tasks t.id).1 else st

def rerunDoneP (rejoin : PlantRejoin) (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else st.s.tasks.foldl (rerunStepP rejoin st.s) st

def settlePassDoneP (gate : PlantGate) (rejoin : PlantRejoin) (st : Stepping) : Stepping :=
  settlePassP gate rejoin (rerunDoneP rejoin st)

def settleRoundsP (gate : PlantGate) (rejoin : PlantRejoin) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePassDoneP gate rejoin st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRoundsP gate rejoin fuel next

def settleAttestationsP (gate : PlantGate) (rejoin : PlantRejoin) (st : Stepping) : Stepping :=
  settleRoundsP gate rejoin (st.s.tasks.length + 1) st

def applyOnMainP (gate : PlantGate) (st : Stepping) («at» : Core.Time) (ti : Nat) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) (head : String) : Stepping :=
  let st := moveOnP gate { st with s.movedAt := «at» } ti carried ended worked
  let t := st.s.tasks.getD ti default
  let t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
  { st with s.tasks := putTask st.s.tasks ti t }

def pullRequestEventP (gate : PlantGate) (s : State) («at» : Core.Time) (p : PullRequestEvent) :
    State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMainP gate st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                             head := row.commit, verdict := row.verdict, summary := row.summary,
                                             body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnP gate st ti { word, version := row.version, role := row.role, session := row.session,
                                 head := row.commit, verdict := row.verdict, summary := row.summary,
                                 body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

def reportP (gate : PlantGate) (rejoin : PlantRejoin) (s : State) («at» : Core.Time) (r : Report) :
    State × List Effect := Id.run do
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
  let current := reported == stands && (stands != StepPhase || runsAt s StepPhase r.role)
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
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
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOnP gate st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOnP gate st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOnP gate st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRoundP gate st ti row before «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestationsP gate rejoin st
    (st.s, st.effects)

def returnLackingP (rejoin : PlantRejoin) (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      if aTaskVerifies s0.tasks then
        st := waitVerifying st (taskIndex st.s.tasks t.id).1
      else
        st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsUnread s0 t then
      st := rejoin st (taskIndex st.s.tasks t.id).1
  return st

def settleP (gate : PlantGate) (rejoin : PlantRejoin) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLackingP rejoin (joinCarried (releaseHeldRetro (endOverRuns
    (settleAttestationsP gate rejoin (releaseVerifying st)) none)))
  (st.s, st.effects)

def stepP (gate : PlantGate) (rejoin : PlantRejoin) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportP gate rejoin s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEventP gate s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settleP gate rejoin s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

/-! ## Over the copy's gate and rejoin the copies are the copy's functions -/

theorem passAttestedP_copy : passAttestedP mergeAttested = passAttested := rfl

theorem moveOnP_copy : moveOnP mergeAttested = moveOn := by
  funext st ti carried ended worked
  unfold moveOnP moveOn
  rw [passAttestedP_copy]

theorem settleRoundP_copy : settleRoundP mergeAttested = settleRound := by
  funext st ti row before at_ carried ended worked
  unfold settleRoundP settleRound
  rw [moveOnP_copy]

theorem settlePassP_copy : settlePassP mergeAttested rejoinAttester = settlePass := by
  funext st
  unfold settlePassP settlePass
  rw [moveOnP_copy]

theorem rerunDoneP_copy : rerunDoneP rejoinAttester = rerunDone := rfl

theorem settlePassDoneP_copy : settlePassDoneP mergeAttested rejoinAttester = settlePassDone := by
  funext st
  unfold settlePassDoneP settlePassDone
  rw [settlePassP_copy, rerunDoneP_copy]

theorem settleRoundsP_copy : settleRoundsP mergeAttested rejoinAttester = settleRounds := by
  funext fuel
  induction fuel with
  | zero => funext st; rfl
  | succ n ih =>
    funext st
    unfold settleRoundsP settleRounds
    rw [settlePassDoneP_copy, ih]

theorem settleAttestationsP_copy : settleAttestationsP mergeAttested rejoinAttester = settleAttestations := by
  funext st
  unfold settleAttestationsP settleAttestations
  rw [settleRoundsP_copy]

theorem applyOnMainP_copy : applyOnMainP mergeAttested = applyOnMain := by
  funext st at_ ti carried ended worked head
  unfold applyOnMainP applyOnMain
  rw [moveOnP_copy]

theorem pullRequestEventP_copy : pullRequestEventP mergeAttested = pullRequestEvent := by
  funext s at_ p
  unfold pullRequestEventP pullRequestEvent
  rw [applyOnMainP_copy, moveOnP_copy]

theorem reportP_settleStep_copy : reportP.settleStep mergeAttested rejoinAttester = report.settleStep := by
  funext st
  unfold reportP.settleStep report.settleStep
  rw [settleAttestationsP_copy]

theorem reportP_copy : reportP mergeAttested rejoinAttester = report := by
  funext s at_ r
  unfold reportP report
  rw [moveOnP_copy, settleRoundP_copy, reportP_settleStep_copy]

theorem returnLackingP_copy : returnLackingP rejoinAttester = returnLacking := rfl

/-- **The copies are the copy's step** over the copy's gate and rejoin, so a plant changes only the function it names. -/
theorem stepP_copy : stepP mergeAttested rejoinAttester = step := by
  funext s e
  unfold stepP step settleP settle
  rw [reportP_copy, pullRequestEventP_copy, settleAttestationsP_copy, returnLackingP_copy]

/-! ## The planted steps -/

/-- Both plants: the step of the window's historical route (820d84dc's `GateFixes.stepB` over today's copy). -/
def stepOld : State → Event → State × List Effect := stepP oldGate oldRejoin

/-- Plant G alone: the old gate, the guarded rejoin. -/
def stepOldGate : State → Event → State × List Effect := stepP oldGate rejoinAttester

/-- Plant R alone: today's gate, the unguarded rejoin. -/
def stepOldRejoin : State → Event → State × List Effect := stepP mergeAttested oldRejoin

end Workflow.Witnesses.WindowFullPlant
