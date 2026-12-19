import Cores.Workflow.ProgressStated

/-!
# ProgressMergedGateWaits: row 4 as a plant of the whole step, refuted by one fact

INFRA-6532 R12, row 4 of the model-coverage report (the draft's section 5): before LEGION's decision of 2026-12-17
04:13Z a task that merges, waiting for attestation at the merge's gate, whose own pull request merged to main and whose
own head's read lacks an input, waited at the gate forever: the gate needed its own coverage, which a read that lacks an
input never gives, and the settle's last pass does not return a task whose own pull request merged
(`Faults/MergedGateWaits.lean`, `todayGate`, `:27-35`).

The plant puts that gate back as a whole step. The gate (`mergeAttested`, `Attest.lean:948-958`) is called only by
`passAttested` (`Attest.lean:999`), which is called only by `moveOn` (`Step.lean:290`), which `settleRound`, the
settle's pass `settlePass`, `pullRequestEvent` and `report` call (and the engine's review handler and round settle,
`ReviewHandler.lean`, `Fact.lean`, engine writes the plant leaves as the copy has them); `settleRounds` repeats
`settlePassDone`, the rerun of the done attesters (`rerunDone`) then `settlePass`, and `settleAttestations` runs it;
`settle` and `report` call `settleAttestations`, and `step` calls `report`, `pullRequestEvent` and `settle`. So this
module copies each of them over a gate `gate` (`passAttestedGate`, `moveOnGate`, `settleRoundGate`, `settlePassGate`,
`settleRoundsGate`, `settleAttestationsGate`, `pullRequestEventGate`, `reportGate`, `settleGate`, `stepGate`); over the
copy's gate they are the copy's step (`stepGate_copy`), and the plant `stepWith` is `stepGate todayGate`: the copy's
step with `mergeAttested` replaced by `todayGate` and nothing else.

The fact, on `Witnesses/MergedGate.lean`'s `mergedLacking` before the read's answer (copied here with the running steps
known): `a` done at `head-a`; `m` implements, needs `a`, merges, waits for attestation at its merge's gate at place 1,
its implementer's row completed at `h`, its own pull request #7, the issue's, merged to main at `h`, no read of `h`, its
run standing, so its read is due (M4, `before_read`). The fact's one act is the engine's write of that read's answer,
which holds `m`'s own head and not `a`, an answer the engine's guard takes (`PullHeadRules.ReadAnswerOK`) and puts over
`m`'s joined inputs, which hold none (`PullHeadRules.answered`, `EngineWrite.readAnswer`); then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: the fact leaves `m` open with no next move (`stuck`): the planted gate stays
  shut, the settle's last pass does not return `m`, its read is answered, and every other task is done.
- `refutes_excluded : ¬ FactKeepsProgressExcluded stepWith`: the registered guarantee, the close's stated exclusions
  carried (`ProgressStated.lean`), fails on the same fact from `before`, which also keeps `KeptAll` (`before_keptAll`),
  under the fact's loads (`acts_loads`): its result holds none of the exclusions (`planted_excluded`). Before the
  settle's fixpoint (LEGION 2026-12-18 01:41Z) the result
  fell into the exclusion `AttestationReleasable`, which read the copy's gate, the rule the plant replaces; the fixpoint
  removed that exclusion, so the stall refutes the guarantee itself.
- `control`: the copy's `step` on the same fact lets `m` through the gate: `m` is verifying at its merge, finished, and
  every open task of the state it leaves has a next move (there is none).
-/

namespace Workflow.Faults.ProgressMergedGateWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- The merge's gate before LEGION's decision of 2026-12-17 04:13Z (`Faults/MergedGateWaits.lean:27-35`): the copy's
`mergeAttested` (`Attest.lean`) with no opening for a task whose work is on main: it opens on the task's own coverage
alone. -/
def todayGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t), st)

/-- `passAttested` (`Attest.lean:977-1008`) over the gate `gate`. -/
def passAttestedGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) : Bool × Stepping :=
    Id.run do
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

/-- `moveOn` (`Step.lean:287-307`) over the gate `gate`. -/
def moveOnGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttestedGate gate st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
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

/-- `settleRound` (`Step.lean:447-468`) over the gate `gate`. -/
def settleRoundGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) (row : Row) (before : Round)
    («at» : Core.Time) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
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
    return moveOnGate gate st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return openRound (tellStuckMergeState st t row r) ti worked
    return openRound (stuckRound st t row before r) ti worked
  return openRound st ti worked

/-- `settlePass` (`Step.lean:488-543`) over the gate `gate`. -/
def settlePassGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) : Stepping := Id.run do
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
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    let unstood := row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person)
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t &&
        (unstood || rejected || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    if unstood then
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      st := reenterReview st ti
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOnGate gate st ti
      { word, version := row.version, role := row.role, session := row.session, head := row.commit,
        verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- `settleRounds` (`Step.lean:579-584`) over the gate `gate`: the rerun of the done attesters (`rerunDone`, which reads
no gate) and the pass again, until a pass changes nothing. -/
def settleRoundsGate (gate : Stepping → Nat → Bool × Stepping) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePassGate gate (rerunDone st)
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else settleRoundsGate gate fuel next

/-- `settleAttestations` (`Step.lean:591-592`) over the gate `gate`. -/
def settleAttestationsGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) : Stepping :=
  settleRoundsGate gate (st.s.tasks.length + 1) st

/-- `pullRequestEvent` (`Step.lean:631-661`) over the gate `gate`: its rule 2 at a task's merge (`atMergePull`) reads no
gate. -/
def pullRequestEventGate (gate : Stepping → Nat → Bool × Stepping) (s : State) («at» : Core.Time)
    (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if found && standing (s.tasks.getD ti default) == Merging then
    let merged := atMergePull st (s.tasks.getD ti default) p.pullRequest
    return (merged.s, merged.effects)
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnGate gate st ti
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- `report` (`Step.lean:671-849`) over the gate `gate`. -/
def reportGate (gate : Stepping → Nat → Bool × Stepping) (s : State) («at» : Core.Time) (r : Report) :
    State × List Effect := Id.run do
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
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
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
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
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
  if current && passesHeadless s t stands { row with commit := r.commit } r then
    return refuse st 400 "HANDOFF_HEAD_REQUIRED" (headRequiredWords t.id (completionOfWords reported s.issue))
  if current && stands == Merging && r.role == Merger && s.pullRequest.state == "" then
    return refuse st 409 "MERGE_NO_PULL_REQUEST" (mergeNoPullRequestWords s.issue t.id)

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := max «at» 1, failedTasks := r.failedTasks }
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
    st := moveOnGate gate st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOnGate gate st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOnGate gate st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRoundGate gate st ti row before «at» carried ended worked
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
    let st := settleAttestationsGate gate st
    (st.s, st.effects)

/-- `settle` (`Step.lean:1109-1112`) over the gate `gate`. -/
def settleGate (gate : Stepping → Nat → Bool × Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestationsGate gate st) none)))
  (st.s, st.effects)

/-- `step` (`Step.lean:1120-1131`) over the gate `gate`. -/
def stepGate (gate : Stepping → Nat → Bool × Stepping) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportGate gate s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEventGate gate s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settleGate gate s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

/-! Over the copy's gate the copies are the copy's functions: they differ from them in the gate alone. -/

theorem passAttestedGate_copy : passAttestedGate mergeAttested = passAttested := rfl

theorem moveOnGate_copy : moveOnGate mergeAttested = moveOn := by
  funext st ti carried ended worked
  unfold moveOnGate moveOn
  rw [passAttestedGate_copy]

theorem settleRoundGate_copy : settleRoundGate mergeAttested = settleRound := by
  funext st ti row before at_ carried ended worked
  unfold settleRoundGate settleRound
  rw [moveOnGate_copy]

theorem settlePassGate_copy : settlePassGate mergeAttested = settlePass := by
  funext st
  unfold settlePassGate settlePass
  rw [moveOnGate_copy]

theorem settleRoundsGate_copy : settleRoundsGate mergeAttested = settleRounds := by
  funext n
  induction n with
  | zero => funext st; rfl
  | succ n ih =>
    funext st
    simp only [settleRoundsGate, settleRounds, settlePassDone, settlePassGate_copy, ih]
    rfl

theorem settleAttestationsGate_copy : settleAttestationsGate mergeAttested = settleAttestations := by
  funext st
  unfold settleAttestationsGate settleAttestations
  rw [settleRoundsGate_copy]

theorem pullRequestEventGate_copy : pullRequestEventGate mergeAttested = pullRequestEvent := by
  funext s at_ p
  unfold pullRequestEventGate pullRequestEvent
  rw [moveOnGate_copy]

theorem reportGate_settleStep_copy : reportGate.settleStep mergeAttested = report.settleStep := by
  funext st
  unfold reportGate.settleStep report.settleStep
  rw [settleAttestationsGate_copy]

theorem reportGate_copy : reportGate mergeAttested = report := by
  funext s at_ r
  unfold reportGate report
  rw [moveOnGate_copy, settleRoundGate_copy, reportGate_settleStep_copy]

theorem stepGate_copy : stepGate mergeAttested = step := by
  funext s e
  unfold stepGate step settleGate settle
  rw [reportGate_copy, pullRequestEventGate_copy, settleAttestationsGate_copy]

/-- The planted step: the copy's step with the merge's gate `mergeAttested` replaced by `todayGate`. -/
def stepWith : State → Event → State × List Effect := stepGate todayGate

/-! ## Reading `Inv` -/

instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Decides a part of `Inv` of a concrete state: unfolds the parts that carry no `Decidable` instance. -/
local macro "inv_decide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  repeat' apply And.intro
  all_goals decide +kernel))

/-- A fact's close leaves an issue that wants agents with an open task that has no next move: `FactKeepsProgress`
fails for the step. -/
theorem refute_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act} {at_ : Core.Time}
    {mid : List Act} (hI : Inv s) (hA : FactActs stepFn at_ mid s [] acts)
    (hout : (factOf stepFn s acts at_ mid).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid) t) : ¬ FactKeepsProgress stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid hI hA (fun _ _ _ => trivial)).2 hout t ⟨hm, hf⟩)

/-! ## The close's exclusions (`Close.Excluded`, `ProgressClose.lean`), read on a concrete state -/

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (Close.NoMergeAtClosedPull s) := by unfold Close.NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- The finding that quantifies over any task reads only a task of the state (`OpenAttesting` names one), so it is
decided over the state's tasks. -/
instance (s : State) : Decidable (Close.HeadsRecorded s) :=
  decidable_of_iff (∀ t ∈ s.tasks, Close.OpenAttesting s t → ∀ u ∈ s.tasks,
      (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attesterInputs s t ∧
        (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ "")
    ⟨fun h t ho => h t ho.1 ho, fun h t _ ho => h t ho⟩

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered, whatever it reaches. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, Close.OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ Close.FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-- A fact's close leaves a result that holds none of the close's stated exclusions, in an issue that wants agents,
with an open task that has no next move: the guarantee with the stated exclusions carried fails for the step. -/
theorem refute_excluded_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act}
    {at_ : Core.Time} {mid : List Act} (hI : Inv s) (hK : Progress.KeptAll s) (hA : FactActs stepFn at_ mid s [] acts)
    (hL : Progress.FactLoads stepFn s acts at_ mid) (hX : Close.StatedExcluded (factOf stepFn s acts at_ mid))
    (hout : (factOf stepFn s acts at_ mid).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid) t) : ¬ FactKeepsProgressExcluded stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid hI hK hA hL).2 hX (fun _ _ _ => trivial) hout t ⟨hm, hf⟩)

/-! ## The fact -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- `m` at the merge's gate, no read of its head `h`, its own pull request merged to main at `h`. -/
def mTask : Task :=
  { (default : Task) with
    id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"], passedHead := "h",
    joinedHead := "h", pullState := PullRequestMerged, pullHead := "h", line := [implStep, mergeStep] }

/-- `m`'s own pull request #7 as the issue's, merged to main. -/
def mPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestMerged, head := "h", repo := "o/r", number := 7, task := "m" }

/-- Before the fact: `Witnesses/MergedGate.lean`'s `atGate` with no read of `h` and `m`'s run standing. -/
def before : State :=
  { (default : State) with
    attests := true, issue := "L-1", generation := 1, owner := "arch", runningAgentsKnown := true,
    tasks := [aTask, mTask], pullRequest := mPull,
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1, commit := "h" }],
    runs := [{ (default : Run) with
      task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }] }

/-- The answer of the read of `h`: `m`'s own head, and not `a`. -/
def lackingRead : List Input := [{ key := "head:m", head := "h" }]

/-- The engine's write of the read's answer, put over `m`'s joined inputs (`PullHeadRules.answered`), which hold none,
with the inputs the read compared (`readInputs`): the read, which stands, lacks `a` (`Witnesses/MergedGate.lean`'s
`mergedLacking`). -/
def answered : State :=
  withTask before 1
    { taskAt before 1 with
      joinedInputs := PullHeadRules.answered (taskAt before 1) lackingRead,
      readCompared := (readInputs before (taskAt before 1)).1, readComparedKnown := true }

def acts : List Act := [.write answered]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 []

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- `before` has no evidence and no passed task, so it keeps `Kept`. -/
theorem before_kept : Progress.Kept before :=
  Progress.kept_empty rfl (by unfold Progress.PassedNoMerge; decide +kernel)

/-- `before` keeps every invariant of the evidence and the plan (`KeptAll`), decided. -/
theorem before_keptAll : Progress.KeptAll before :=
  ⟨before_kept, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Before the fact `m` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the read's answer is a
write of the engine that its guard takes (the plan attests, `m` waits for its attestation, its run the latest at its
place, and `PullHeadRules.ReadAnswerOK`: of `m`'s joined head, the join ready, the answer `m`'s own head, the pull
request at the joined head), which leaves the loader's contract, no hold and the running steps as they were. -/
theorem acts_ok (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn answered (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn answered (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn answered (NewSettle 100)).1.generation)).2) :
    FactActs stepFn 100 [] before [] acts := by
  refine ⟨trivial, [], [],
    .readAnswer before 1 lackingRead (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

/-- The fact meets `FactActsN` (`FactActs` with the loader's frame after its write; no report). -/
theorem acts_okN (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn answered (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn answered (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn answered (NewSettle 100)).1.generation)).2) :
    FactActsN stepFn 100 [] before [] acts := by
  refine ⟨trivial, [], [],
    .readAnswer before 1 lackingRead (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

/-- The fact's loads (`FactLoads`) with the plant: its acts as `FactActsN` admits them, its write narrowed
(`Progress.WriteNarrowed`: no end of every task) with the rows sorted, no act inside its close, and its result's lines
of the shape. -/
theorem acts_loads : Progress.FactLoads stepWith before acts 100 [] :=
  ⟨acts_okN stepWith (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    ⟨Progress.writeNarrowed_of (by decide +kernel), by decide +kernel, trivial⟩, trivial, by decide +kernel⟩

/-- With the plant, `m` is open and has no next move, whatever notices reach: the planted gate keeps it waiting for
attestation, so it is neither idle nor waiting for its agent or a join; its head's read stands, so none is due; `a`, the
other task, is done, and no task attests. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ planted.tasks.getD 1 default ∈ planted.tasks ∧
      Finished (planted.tasks.getD 1 default) = false ∧
      (planted.tasks.getD 1 default).id = "m" ∧ (planted.tasks.getD 1 default).wait = WaitAttestation ∧
      ¬ NextMove reaches planted (planted.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 4's gate refutes progress: one fact from a state that keeps the invariant leaves `m` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_of before_inv (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) hout hm hf hn

/-- The planted result holds none of the close's exclusions (`Close.Excluded`): its stall is none of the configurations
the guarantee leaves out. -/
theorem planted_excluded : Close.Excluded planted := by
  constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)

/-- Row 4's gate refutes the registered guarantee, the close's stated exclusions carried (`FactKeepsProgressExcluded`,
`ProgressStated.lean`): the same fact from `before`, which keeps `KeptAll`, under its loads, whose result is not
excluded. -/
theorem refutes_excluded : ¬ FactKeepsProgressExcluded stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_excluded_of before_inv before_keptAll (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) acts_loads
    ⟨planted_excluded.mergeAtClosedPull, planted_excluded.finishedAttesterUncovered, planted_excluded.workNotStanding⟩
    hout hm hf hn

/-- A state whose every task is finished has no open task, so it is progressing. -/
theorem progressing_of_finished {reaches : Notice → Prop} {s : State} (h : ∀ t ∈ s.tasks, Finished t = true) :
    Progressing reaches s := fun _ t ht => absurd (h t ht.1) (by simp [ht.2])

/-- The control: the copy's step meets the same fact's contract, and lets `m` through the gate it stands merged at:
`m` is verifying at its merge, finished, and every task of the state is finished, so every open task (none) has a next
move. -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] before [] acts ∧ (copied.tasks.getD 1 default).id = "m" ∧
      (copied.tasks.getD 1 default).state = TaskVerifying ∧ Finished (copied.tasks.getD 1 default) = true ∧
      Progressing reaches copied :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, progressing_of_finished (by decide +kernel)⟩

/-- info: 'Workflow.Faults.ProgressMergedGateWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressMergedGateWaits.refutes_excluded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_excluded
/-- info: 'Workflow.Faults.ProgressMergedGateWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressMergedGateWaits
