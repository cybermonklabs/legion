import Cores.Workflow.ProgressStated

/-!
# ProgressMergedGateWaits: row 4 as a plant of the whole step, refuted by one fact

INFRA-6532 R12, row 4 of the model-coverage report (the draft's section 5): before LEGION's decision of 2026-12-17
04:13Z a task that merges, waiting for attestation at the merge's gate, whose own pull request merged to main and whose
own head's read lacks an input, waited at the gate forever: the gate needed its own coverage, which a read that lacks an
input never gives, and the settle's last pass does not return a task whose work is on main
(`Faults/MergedGateWaits.lean`, `todayGate`, `:27-35`).

The plant puts that gate back as a whole step. `stepGate` takes a gate argument; `stepGate_copy` relates the
ordinary gate to `step`, and `stepWith` uses `todayGate` instead. The gate is threaded through the report, pull
request, sign-off and settle paths, including when a joined group takes a member's report.

The fact, on `Witnesses/MergedGate.lean`'s `mergedLacking` before the read's answer (copied here with the running steps
known): `a` done at `head-a`; `m` implements, needs `a`, merges, waits for attestation at its merge's gate at place 1,
its implementer's row completed at `h`, its own pull request #7, the issue's, merged to main at `h`, no read of `h`, its
run standing, so its read is due (M4, `before_read`). The fact's one act is the engine's write of that read's answer
(main's rule E1, `EngineWrite.readAnswer`, `Fact.lean:262-264`), which holds `m`'s own head and not `a`, an answer the
engine's guard takes (`ReadAnswerOK`), written in place of `m`'s joined inputs with the digest of the inputs the read
compared (`answeredTask`, `Fact.lean:213-215`): the read stands and lacks `a`; then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: from `before`, which keeps `Inv` and `Kept` (no evidence, `kept_empty`),
  the fact leaves `m` open with no next move (`stuck`): the planted gate stays shut, the settle's last pass does not
  return `m` (its work is on main), its read is answered, and every other task is done.
- `control`: the copy's `step` on the same fact lets `m` through the gate, which #10082 opens on a task on main once
  every other task is done (`Attest.lean:927-931`): `m` is verifying at its merge, finished, and every open task of the
  state it leaves has a next move (there is none).
-/

namespace Workflow.Faults.ProgressMergedGateWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- The merge's gate before LEGION's decision of 2026-12-17 04:13Z (`Faults/MergedGateWaits.lean:27-35`): no task stands
as merged at it; it opens on the task's own coverage alone. -/
def todayGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t && taskAttested st.s t.id &&
    attesterCovered st.s t && containsAttestationHeads st.s t, st)

/-- `passAttested` (`Attest.lean:986-1013`) over the gate `gate`. -/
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
    let head := passHead st.s.rows t step row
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

/-- `moveOn` (`Step.lean:385-406`) over the gate `gate`. -/
def moveOnGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  if let some g := st.group then
    return { st with group := some { g with reported := true } }
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttestedGate gate st ti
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

private def passGroupGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat)
    (reports : List MemberReport) : Stepping :=
  let t := st.s.tasks.getD ti default
  let carried := carriedOf reports false
  let handoff := carriedReport carried
  let ended := endGroupRuns st t reports carried 0
  let t := { t with groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }
  let st := { ended.1 with s.tasks := putTask ended.1.s.tasks ti t }
  let owed := st.effects.length
  let st := moveOnGate gate { st with carry := groupReportsOf reports } ti handoff ended.2.1 ended.2.2
  let st := if reports.any (fun m => m.step.phase == Accepting) then
    { st with effects := markAccepted st.effects owed t.id carried.place } else st
  { st with carry := [] }

private def settleGroupGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat)
    (inputWaiters : List AgentWaiter) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.state != TaskRunning || t.wait != "" || !grouped t || st.s.lingers then return st
  let members := groupOf t
  if members.any (fun p => !tookReport t p) then return startWaitingMembers st ti inputWaiters
  let reports := members.map (readMember st t)
  if reports.any (·.onItsWay) then return st
  let head := groupHead st.s t
  let stale := reports.filter fun m => head != "" && (m.head != head || m.invalidated)
  if !stale.isEmpty then return rerunMembers st ti reports stale head
  let earliest := unreadyEarlier st.s t head
  if earliest != 0 && !onMain t then return enterGroupAgain st ti earliest
  if reports.any (!·.passed) then return returnGroup st ti reports
  if earliest != 0 || reports.any (·.waiting) then return st
  return passGroupGate gate st ti reports

/-- `settleRound` (`Step.lean:598-619`) over the gate `gate`. -/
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

/-- `settlePass` (`Step.lean`), the copy's one pass, over the gate `gate`. -/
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
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
        st := rejoinAttester st ti true
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && carriedTo t row.decision.head &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := moveEnding st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOnGate gate st ti { word, version := row.version, role := row.role, session := row.session,
                               head := row.commit, verdict := row.verdict, summary := row.summary,
                               body := row.report } ended worked)
  return st

/-- `settleSignOffs` (`Step.lean`) over the gate `gate`. -/
def settleSignOffsGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) : Stepping := Id.run do
  if st.s.lingers || signOffHeld st.s then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !signedOff st.s t then
      continue
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (_, worked) := endingOf st.s t Accepting row entry
    st := acceptedMove step.phase t st.effects.length (moveOnGate gate st ti (acceptedReport st.s t) default worked)
  return st

/-- `attestRound` (`Step.lean:786-787`) over the gate `gate`: the sign-off pass, then the attestation pass. -/
def attestRoundGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) : Stepping :=
  settlePassGate gate (settleSignOffsGate gate st)

/-- `settleRounds` (`Step.lean`) over the gate `gate`. -/
def settleRoundsGate (gate : Stepping → Nat → Bool × Stepping) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := attestRoundGate gate st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRoundsGate gate fuel next

/-- `settleAttestations` (`Step.lean`) over the gate `gate`. -/
def settleAttestationsGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) : Stepping :=
  settleRoundsGate gate (st.s.tasks.length + 1) st

private def afterMemberReportGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) (first : Int64)
    (inputWaiters : List AgentWaiter) : Stepping :=
  let g := st.group.getD { place := 0 }
  let st := { st with group := none }
  let t := { st.s.tasks.getD ti default with «at» := first }
  let t := if g.reported then
      let t := { t with groupTaken := put t.groupTaken g.place compare }
      let step := stepAt t g.place
      if step.2 && g.failed && step.1.phase != Reviewing then
        let target := returnPlace t g.returnTo
        if t.groupReturnTo == 0 || target < t.groupReturnTo then { t with groupReturnTo := target } else t
      else t
    else t
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := if g.reported then settleGroupGate gate (forgetMember st t.id g.place) ti inputWaiters else st
  if g.settle then settleAttestationsGate gate st else st

/-- `applyOnMain` over the gate `gate`. -/
def applyOnMainGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) («at» : Core.Time) (ti : Nat)
    (carried : Handoff) (ended : Notice) (worked : StepRecord) (head : String) : Stepping :=
  let st := moveOnGate gate { st with s.movedAt := «at» } ti carried ended worked
  let t := st.s.tasks.getD ti default
  let t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
  { st with s.tasks := putTask st.s.tasks ti t }

private def releaseImplementationGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat)
    (tells : Bool) : Stepping := Id.run do
  let s := st.s
  let t := s.tasks.getD ti default
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
    return st
  let pr := s.pullRequest
  let mut st := st
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
        st := applyOnMainGate gate st st.«at» ti { word, version := row.version, role := row.role, session := row.session,
                                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                                body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := st.«at» }
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnGate gate st ti { word, version := row.version, role := row.role, session := row.session,
                                    head := row.commit, verdict := row.verdict, summary := row.summary,
                                    body := row.report } ended worked
  else if tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return st

private def releaseGroupMembersGate (gate : Stepping → Nat → Bool × Stepping) (t : Task) (ti : Nat) (tells : Bool)
    (inputWaiters : List AgentWaiter) : List Int64 → Stepping → Stepping
  | [], st => settleGroupGate gate st ti inputWaiters
  | place :: places, st =>
    let step := (stepAt t place).1
    let row := rowAt st.s.rows t.id place step.role
    if step.phase == Implementing && !tookReport t place && row.completed != 0 then
      let member := { st with
        s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) place)
        group := some { place } }
      let released := releaseImplementationGate gate member ti tells
      let restored := afterMemberReportGate gate released ti t.«at» inputWaiters
      if (released.group.getD { place := 0 }).reported then restored
      else releaseGroupMembersGate gate t ti tells inputWaiters places restored
    else releaseGroupMembersGate gate t ti tells inputWaiters places st

private def releaseGroupImplementationGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat)
    (tells : Bool) (inputWaiters : List AgentWaiter) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait == "" then releaseGroupMembersGate gate t ti tells inputWaiters (groupOf t) st
  else settleGroupGate gate st ti inputWaiters

/-- The pull request event, with the same gate through serial and joined release. -/
def pullRequestEventGate (gate : Stepping → Nat → Bool × Stepping) (s : State) («at» : Core.Time)
    (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let st : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if stepsPassed t then
    return (st.s, [])
  if groupEvent s p then
    return (if !s.lingers then releaseGroupImplementationGate gate st ti p.tells s.agentWaiters else st).out
  if t.state != TaskRunning || standing t != Implementing then
    return (st.s, [])
  return (releaseImplementationGate gate st ti p.tells).out

private def reportOnGate (gate : Stepping → Nat → Bool × Stepping) (st0 : Stepping) (r : Report) :
    Stepping := Id.run do
  let s := st0.s
  let «at» := st0.«at»
  let mut st := st0
  if r.returnTo < 0 then
    return reportOn.fin st (refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo))
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return reportOn.fin st (servesNoRun st (s.tasks.getD ti default) r)
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return reportOn.fin st (refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported))
  if r.role == Architect then
    return reportOn.fin st (refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue))
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return reportOn.fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue))
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return reportOn.fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue))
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
    return reportOn.fin st (refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker))
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return reportOn.fin st (refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding))
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return reportOn.fin st (refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue))
    else if r.entry > entry.entry then
      return reportOn.fin st (refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry))
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s entry.task entry.place && (st.group.isNone || r.claim != "" && s.runningAgentsKnown &&
          !(s.agentWaiters.any (fun w => w.task == entry.task && w.place == entry.place &&
            w.generation == s.generation && w.episode != 0)) &&
          s.runningAgents.any (fun a => a.task == t.id && a.place == entry.place && !a.childrenHeld &&
            a.claimAgent != "") && !memberBusy s t step r.claim) then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return reportOn.fin st (refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause))
  let reported := reportedPhase s r stands
  if reported == stands && !reportPlaced s t place r then
    return reportOn.fin st (refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands))
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return reportOn.fin st (refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue))
  if writesAcceptance s t row then
    return reportOn.fin st (refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue))
  if s.lingers then
    return reportOn.fin st (refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue))
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return reportOn.fin st (refuseSpent st r "RETURN_REFUSED" words)
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return reportOn.fin st (refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words)
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return reportOn.fin st (refuse st 409 code words)
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return reportOn.fin st (refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word))
  if !takes && r.body != "" then
    return reportOn.fin st (refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue))
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return reportOn.fin st (refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue)))
  if !endsRetro && r.rating != 0 then
    return reportOn.fin st (refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue)))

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
    return if st0.group.isSome then reportOn.settleOwed st else settleStep st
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
    return if st0.group.isSome then reportOn.settleOwed st else settleStep st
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
  return if st0.group.isSome then reportOn.settleOwed st else settleStep st
where
  settleStep (st : Stepping) : Stepping := settleAttestationsGate gate st

private def lateMemberGate (gate : Stepping → Nat → Bool × Stepping) (st : Stepping) (r : Report) (ti : Nat) :
    State × List Effect :=
  if decide (r.returnTo < 0) || r.serving == 0 || r.serving != st.s.generation || r.generation != st.s.generation then
    (reportOnGate gate st r).out
  else
    let t := st.s.tasks.getD ti default
    let m := groupMember t r.role
    if lateMemberReview st.s t m r then
      let member := { st with s.tasks := putTask st.s.tasks ti (memberView t m), group := some { place := m } }
      (afterMemberReportGate gate (reportOnGate gate member r) ti t.«at» st.s.agentWaiters).out
    else
      refuse st 409 "HANDOFF_NO_RUN" (lateMemberRefusedWords st.s.issue t.id r.role)

def reportGate (gate : Stepping → Nat → Bool × Stepping) (s : State) («at» : Core.Time) (r : Report) :
    State × List Effect :=
  let m := reportMember s r
  if m.2 == 0 then (reportOnGate gate { s, effects := [], «at» } r).out
  else if !memberStanding (s.tasks.getD m.1 default) m.2 then
    lateMemberGate gate { s, effects := [], «at» } r m.1
  else
    let t := s.tasks.getD m.1 default
    let view : State := { s with tasks := putTask s.tasks m.1 (memberView t m.2) }
    (afterMemberReportGate gate (reportOnGate gate { s := view, effects := [], «at», group := some { place := m.2 } } r)
      m.1 t.«at» s.agentWaiters).out

/-- `settle` (`Step.lean:1863-1866`) over the gate `gate`: the release of the waits for a verifying first, then the
attestation settle over `gate` and the passes after it. -/
def settleGate (gate : Stepping → Nat → Bool × Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestationsGate gate (releaseVerifying st))
    none)))
  (st.s, st.effects)

/-- `signOff` (`Step.lean`) over the gate `gate`. -/
def signOffGate (gate : Stepping → Nat → Bool × Stepping) (s : State) (at_ : Core.Time) (task : String) :
    State × List Effect :=
  let j := signOffJudged s task
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    if grouped t then
      let place := joinedAcceptance t
      let head := groupHead s t
      let row := rowAt s.rows t.id place (stepAt t place).1.role
      let row := if row.completed == 0 || row.commit != head then { row with completed := at_, commit := head } else row
      let st := afterMemberReportGate gate
        { s := { s with rows := putRow s.rows row }, effects := [], «at» := at_,
          group := some { place, reported := true, settle := true } }
        j.2.2 t.«at» s.agentWaiters
      (st.s, st.effects)
    else
      let st := settleAttestationsGate gate
        { s := { s with rows := putRow s.rows (signedOffRow s t at_) }, effects := [], «at» := at_ }
      (st.s, st.effects)

/-- `step` (`Step.lean:1950-1965`) over the gate `gate`. -/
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
  else if e.kind == EventSignOff then signOffGate gate s e.«at» e.signOffTask
  else if e.kind == EventBackward then backward s e.«at» e.backward
  else if e.kind == EventRetry then retry s e.«at» e.retry
  else if e.kind == EventWorkerLost then workerLost s e.«at» e.workerLost
  else (s, [])

/-! Over the copy's gate the copies are the copy's functions: they differ from them in the gate alone. -/

theorem passAttestedGate_copy : passAttestedGate mergeAttested = passAttested := rfl

theorem moveOnGate_copy : moveOnGate mergeAttested = moveOn := by
  funext st ti carried ended worked
  unfold moveOnGate moveOn
  rw [passAttestedGate_copy]

private theorem passGroupGate_copy : passGroupGate mergeAttested = passGroup := by
  funext st ti reports
  unfold passGroupGate passGroup
  rw [moveOnGate_copy]

private theorem settleGroupGate_copy : settleGroupGate mergeAttested = settleGroup := by
  funext st ti waiters
  unfold settleGroupGate settleGroup
  rw [passGroupGate_copy]

theorem settleRoundGate_copy : settleRoundGate mergeAttested = settleRound := by
  funext st ti row before at_ carried ended worked
  unfold settleRoundGate settleRound
  rw [moveOnGate_copy]

theorem settlePassGate_copy : settlePassGate mergeAttested = settlePass := by
  funext st
  unfold settlePassGate settlePass
  rw [moveOnGate_copy]

theorem settleSignOffsGate_copy : settleSignOffsGate mergeAttested = settleSignOffs := by
  funext st
  unfold settleSignOffsGate settleSignOffs
  rw [moveOnGate_copy]

theorem attestRoundGate_copy : attestRoundGate mergeAttested = attestRound := by
  funext st
  unfold attestRoundGate attestRound
  rw [settlePassGate_copy, settleSignOffsGate_copy]

theorem settleRoundsGate_copy : settleRoundsGate mergeAttested = settleRounds := by
  funext fuel
  induction fuel with
  | zero => funext st; rfl
  | succ n ih =>
    funext st
    unfold settleRoundsGate settleRounds
    rw [attestRoundGate_copy, ih]

theorem settleAttestationsGate_copy : settleAttestationsGate mergeAttested = settleAttestations := by
  funext st
  unfold settleAttestationsGate settleAttestations
  rw [settleRoundsGate_copy]

private theorem afterMemberReportGate_copy : afterMemberReportGate mergeAttested = afterMemberReport := by
  funext st ti first waiters
  unfold afterMemberReportGate afterMemberReport
  rw [settleGroupGate_copy, settleAttestationsGate_copy]

theorem signOffGate_copy : signOffGate mergeAttested = signOff := by
  funext s at_ task
  unfold signOffGate signOff
  rw [afterMemberReportGate_copy, settleAttestationsGate_copy]

theorem applyOnMainGate_copy : applyOnMainGate mergeAttested = applyOnMain := by
  funext st at_ ti carried ended worked head
  unfold applyOnMainGate applyOnMain
  rw [moveOnGate_copy]

private theorem releaseImplementationGate_copy : releaseImplementationGate mergeAttested = releaseImplementation := by
  funext st ti tells
  unfold releaseImplementationGate releaseImplementation
  rw [applyOnMainGate_copy, moveOnGate_copy]

private theorem releaseGroupMembersGate_copy (t : Task) (ti : Nat) (tells : Bool) (waiters : List AgentWaiter) :
    releaseGroupMembersGate mergeAttested t ti tells waiters = releaseGroupMembers t ti tells waiters := by
  funext places
  induction places with
  | nil =>
    funext st
    unfold releaseGroupMembersGate releaseGroupMembers
    rw [settleGroupGate_copy]
  | cons place places ih =>
    funext st
    unfold releaseGroupMembersGate releaseGroupMembers
    rw [releaseImplementationGate_copy, afterMemberReportGate_copy, ih]

private theorem releaseGroupImplementationGate_copy :
    releaseGroupImplementationGate mergeAttested = releaseGroupImplementation := by
  funext st ti tells waiters
  unfold releaseGroupImplementationGate releaseGroupImplementation
  rw [releaseGroupMembersGate_copy, settleGroupGate_copy]

theorem pullRequestEventGate_copy : pullRequestEventGate mergeAttested = pullRequestEvent := by
  funext s at_ p
  unfold pullRequestEventGate pullRequestEvent
  rw [releaseImplementationGate_copy, releaseGroupImplementationGate_copy]

theorem reportGate_settleStep_copy : reportOnGate.settleStep mergeAttested = reportOn.settleStep := by
  funext st
  unfold reportOnGate.settleStep reportOn.settleStep
  rw [settleAttestationsGate_copy]

private theorem reportOnGate_copy : reportOnGate mergeAttested = reportOn := by
  funext st r
  unfold reportOnGate reportOn
  rw [moveOnGate_copy, settleRoundGate_copy, reportGate_settleStep_copy]

private theorem lateMemberGate_copy : lateMemberGate mergeAttested = lateMember := by
  funext st r ti
  unfold lateMemberGate lateMember
  rw [afterMemberReportGate_copy, reportOnGate_copy]

theorem reportGate_copy : reportGate mergeAttested = report := by
  funext s at_ r
  unfold reportGate report
  rw [reportOnGate_copy, lateMemberGate_copy, afterMemberReportGate_copy]

theorem stepGate_copy : stepGate mergeAttested = step := by
  funext s e
  unfold stepGate step settleGate settle
  rw [reportGate_copy, pullRequestEventGate_copy, settleAttestationsGate_copy, signOffGate_copy]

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
    {mid post : List Act} (hI : Inv s) (hK : Progress.Kept s) (hA : FactActs stepFn at_ mid post s [] acts)
    (hout : (factOf stepFn s acts at_ mid post).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid post).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid post) t) : ¬ FactKeepsProgress stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid post (invL_of hI) hK (factActsL_of hA) (fun _ _ _ => trivial)).2.2
    hout t ⟨hm, hf⟩)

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

/-- The digest of the inputs the read of `h` compared, which the engine writes beside its answer (`readKey`). -/
def digest : String := "digest-m"

/-- The engine's write of the read's answer (`answeredTask`): `m`'s joined inputs become its own head, the digest and
the compared inputs' value,
and the inputs the read compared are those `m` needs now, `a` at `head-a`; so the read stands and lacks `a`
(`Witnesses/MergedGate.lean`'s `mergedLacking`). -/
def answered : State := withTask before 1 (answeredTask before (before.tasks.getD 1 default) lackingRead digest "c-m")

def acts : List Act := [.write answered]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 [] []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 [] []

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- `before` has no evidence, so it keeps `Kept`. -/
theorem before_kept : Progress.Kept before := Progress.kept_empty rfl

/-- Before the fact `m` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the read's answer is a
write of the engine of a read due that its guard takes (`ReadAnswerOK`: of `m`'s joined head, the join ready, the
answer `m`'s own head, the pull request at the joined head), which leaves the loader's contract, no hold and the
running steps as they were. -/
theorem acts_ok (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn answered (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn answered (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn answered (NewSettle 100)).1.generation)).2) :
    FactActs stepFn 100 [] [] before [] acts := by
  refine ⟨trivial, [], [],
    .readAnswer before 1 lackingRead digest "c-m" (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, rfl, h2, rfl, trivial⟩ <;> inv_decide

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

/-- Row 4's gate refutes guarantee 1 (`FactKeepsProgress`, `ProgressStated.lean`): one fact from a state that keeps the
invariant and `Kept` leaves `m` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_of before_inv before_kept (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) hout hm hf hn

/-- A state whose every task is finished has no open task, so it is progressing. -/
theorem progressing_of_finished {reaches : Notice → Prop} {s : State} (h : ∀ t ∈ s.tasks, Finished t = true) :
    Progressing reaches s := fun _ t ht => absurd (h t ht.1) (by simp [ht.2])

/-- The control: the copy's step meets the same fact's contract, and lets `m` through the gate it stands merged at:
`m` is verifying at its merge, finished, and every task of the state is finished, so every open task (none) has a next
move. -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] [] before [] acts ∧ (copied.tasks.getD 1 default).id = "m" ∧
      (copied.tasks.getD 1 default).state = TaskVerifying ∧ Finished (copied.tasks.getD 1 default) = true ∧
      Progressing reaches copied :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, progressing_of_finished (by decide +kernel)⟩

/-- info: 'Workflow.Faults.ProgressMergedGateWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ProgressMergedGateWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressMergedGateWaits
