import Cores.Workflow.Step

/-!
# SignOffStaleVisit: a sign-off of an earlier visit moves a task returned into its acceptance (INFRA-6532 S4)

A sign-off is of one visit (the visit guard; Go 0e1b64b4, `core/workflow/step.go`'s `enter` and `review.go`'s
`rejoinedRow`): the entry of a task into its owner's acceptance clears the completion of that place's row
(`clearSignOff`, Step.lean), and so does a rejoin into it (`rejoinedRow`, Review.lean). The store keeps a sign-off until
the place's next run starts, and the loader presents it as the acceptance's row completed, so without the guard a task
sent back into an acceptance the owner signed off on an earlier visit is moved on by that earlier sign-off, in the same
step, by the settle's sign-off pass (`settleSignOffs`).

- `Plant.step`: the plant, the copy's step without the visit guard. `Plant.enter` is the copy's `enter` with no
  `clearSignOff`, and `Plant.rejoinedRow` the copy's `rejoinedRow` keeping the acceptance's completion. Every other
  function in this namespace but `step` is copied word for word from Step.lean (`clearRejoinedRound` from Review.lean):
  each is one the plant must change, since it calls one of the changed functions. `Plant.step` answers the seven events
  whose handlers change (a report, a pull request event, a settle, a sign-off, a move back, a retry and a lost worker)
  with the plant's handlers and every other event with the copy's `step`. Every other definition is the copy's.
- The state is the one of Go's `TestAReturnIntoASignedOffAcceptanceLeavesTheTaskThere`
  (`core/workflow/step_signoff_visit_test.go`): task `a` of LEG-7, on a plan that does not attest, with the implementer,
  the owner's acceptance (owner `LEG-1/architect`) and the tester on its line, stands at its tester's place 3. The
  acceptance's row at 2 is completed at 150: the owner signed it off on the earlier visit. The tester fails at 200 and
  names the acceptance, place 2, to return to (`failToAcceptance`).
- `StandsReturned`: the rule. Where a report returns its task into the owner's acceptance (`ReturnsIntoAcceptance`),
  the task stands there after the step: at that place, running, waiting for nothing, and no effect ends the run of that
  acceptance.
- `copy_meets`: the copy's step meets the rule at the witness (`pastAcceptance 150`) and at its control
  (`pastAcceptance 0`). `refutes`: the plant does not meet it at the witness. `differs`: why. The plant's step reads the
  earlier visit's sign-off as this visit's and moves `a` on to its tester again, ending the acceptance's run, while the
  copy clears that completion and leaves `a` at its acceptance. `control`: with no sign-off on record (the row not
  completed), the fail returns `a` into its acceptance too, and the plant and the copy give the same state and effects.
- The rejoin half, the state of Go's `TestARejoinedAcceptanceWaitsForAFreshSignOff` (same file): on a plan that attests,
  task `c`, whose only step is the owner's acceptance, passed on a join of its need `a` at `a1`, and its acceptance's
  row is completed at 150; `a` has passed again at `a2` (`rejoinStart 150`). The settle at 200 rejoins `c` into its
  acceptance, and the join then lands at `a2` (`joinLanded`). `RejoinStands`: the rejoin rule. Where a settle rejoins a
  task into the owner's acceptance (`RejoinsIntoAcceptance`), the settle after its join lands leaves the task there:
  at that place, running, waiting for nothing, and no effect ends the acceptance's run. `copy_meets_rejoin`: the copy
  meets it at `rejoinStart 150` and at `rejoinStart 0`. `refutes_rejoin`: the plant does not meet it at
  `rejoinStart 150`. `differs_rejoin`: why. The plant's rejoin keeps the completion, so its later settle reads it as
  a sign-off of this visit and passes `c`, ending the acceptance's run. `control_rejoin`: with no sign-off on record,
  the plant and the copy give the same settles. At the witness, a sign-off of this visit after the join lands moves
  `c` on in the copy (Go's own control).
-/

namespace Workflow.Faults.SignOffStaleVisit

/-! ## The plant: the copy's step without the visit guard -/

namespace Plant

/-- The copy's `enter` without the visit guard: its first step forgets the task's running agent and clears no
completion. So an entry into the owner's acceptance keeps the sign-off of an earlier visit on that place's row. -/
def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) : Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried ended reason
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason, fresh } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default fresh

def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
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

def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

def returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  for id in ids do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    let place := lastImplementation input
    if !revocable input || place == 0 then
      continue
    st := returnInput st id place { base with input := id, head := input.passedHead } carried
  return st

def returnAttested (st : Stepping) (ti : Nat) (carried : Handoff) : Bool × Stepping := Id.run do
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
  let verifies := aTaskVerifies st.s.tasks
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := if verifies then holdInputs st failed else returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried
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
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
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
    return moveOn st ti carried ended worked
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return openRound (tellStuckMergeState st t row r) ti worked
    return openRound (stuckRound st t row before r) ti worked
  return openRound st ti worked

/-- The copy's `rejoinedRow` keeping the completion of every row, the owner's acceptance's too: a rejoin into an
acceptance keeps the sign-off of the visit before it. -/
def rejoinedRow (row : Row) (_p : Phase) : Row :=
  { (default : Row) with task := row.task, place := row.place, role := row.role, claim := row.claim,
                         verdict := row.verdict, completed := row.completed,
                         reviewedHead := row.reviewedHead, reviews := row.reviews,
                         decision := if unreported row && row.decision.state == DecisionApproved then row.decision
                                     else default }

def clearRejoinedRound (st : Stepping) (t : Task) (place : Int64) (step : LineStep) : Stepping := Id.run do
  let mut st := { st with s.rows := st.s.rows.map fun row =>
    if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row step.phase else row }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  return st

def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  if aTaskVerifies st.s.tasks then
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

def settlePass (st : Stepping) : Stepping := Id.run do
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
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := moveEnding st.s t step.phase row entry
    st := acceptedMove step.phase t st.effects.length
      (moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                      verdict := row.verdict, summary := row.summary, body := row.report } ended worked)
  return st

def settleSignOffs (st : Stepping) : Stepping := Id.run do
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
    st := acceptedMove step.phase t st.effects.length (moveOn st ti (acceptedReport st.s t) default worked)
  return st

def attestRound (st : Stepping) : Stepping :=
  settlePass (settleSignOffs (settleParts st))

def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := attestRound st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else settleRounds fuel next

def settleAttestations (st : Stepping) : Stepping :=
  verifyUnmerged (settleRounds (st.s.tasks.length + 1) st)

def endHold (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let t := { t with wait := "", pass := t.pass + 1 }
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true default reason default
  return (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := t.«at» } }).2

def applyOnMain (st : Stepping) («at» : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (head : String) : Stepping :=
  let st := moveOn { st with s.movedAt := «at» } ti carried ended worked
  let t := st.s.tasks.getD ti default
  let t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
  { st with s.tasks := putTask st.s.tasks ti t }

def pullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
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
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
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
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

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
  if let some run := exactReportRun s.runs r then
    if let some read := run.auxiliaryRead then
      if run.task != r.task then
        return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" "the extra attestation belongs to another task"
      return completeAuxiliary st run read r
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if r.role == Merger && auxiliaryPending s t.id 0 then
    return refuse st 409 "ATTESTATION_WAITING" attestationWaitingWords
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := reportPlace s t r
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
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if writesAcceptance s t row then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let words := returnRefusal s.issue t place reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return refuse st 409 code words
  let partsReport := isPartsReport t place r current
  if let some refusal := partsReportRefusal s t r partsReport then
    return refuse st refusal.status refusal.code refusal.words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if partsReport && r.record != "" then
    word := SubOwner
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && !partsReport && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row }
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
  st := closeOwed st (fun o => !o.auxiliary && o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if partsReport then
    st := keepPartsReport st ti r
  if !current then
    if r.role == Merger && (stands == Verifying || stands == Done) && owesMerger s t.id then
      st := mergerCompleted st t r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes && (!partsReport || r.record == "") then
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
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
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
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

def releaseHeldRetro (st : Stepping) : Stepping := Id.run do
  if st.s.outOfWorkflow || st.s.lingers || st.s.treeWaits then
    return st
  let mut st := st
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !(stepAt t t.«at»).2 || t.state != TaskHeldForChildren then
      continue
    if !(heldBefore t).2 then
      continue
    let (hold, holds) := retroHoldOf st.s t
    if holds then
      st := holdRetro st ti t hold default
      continue
    let t := { t with state := TaskRunning, retroHeldMovedBack := false }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := { st with s.movedAt := st.«at» }
    st := enter st t false (lastReport st.s t) "" default
  return st

def returnLacking (st : Stepping) : Stepping := Id.run do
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
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))
  (st.s, st.effects)

def signOff (s : State) (at_ : Core.Time) (task : String) : State × List Effect :=
  let j := signOffJudged s task
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    let st := settleAttestations
      { s := { s with rows := putRow s.rows (signedOffRow s t at_) }, effects := [], «at» := at_ }
    (st.s, st.effects)

def moveBack (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (ended : Notice) (worked : StepRecord) :
    Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  t := { t with wait := "", «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true default reason ended
  st := (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := target } }).2
  return st

def applyBackward (st : Stepping) (ti : Nat) (target : Int64) (b : Backward) : Stepping :=
  let s := st.s
  let t := s.tasks.getD ti default
  let stands := actStanding t
  let here := (stepAt t t.«at»).1
  let ending := endingOf s t stands (rowAt s.rows t.id t.«at» here.role) (backwardEntry s t b.role).1
  let toPhase := (stepAt t target).1.phase
  let ended := { ending.1 with summary := "", verdict := "", why := backwardNoticeWords toPhase here.role b.reason }
  let st := { st with s.movedAt := st.«at» }
  let st := if stands == Retro || stands == Merging then
      (emit st { (default : Effect) with
        kind := EffectCarryDefects, step := { (default : StepRecord) with task := t.id, place := t.«at», role := here.role } }).2
    else st
  let st := moveBack st ti target b.reason ended ending.2
  if (st.s.tasks.getD ti default).state == TaskAwaitingChildren then st
  else (emit st { (default : Effect) with
    kind := EffectPost, message := { to := "", role := b.role, body := backwardMoveReason stands toPhase b.role b.reason } }).2

def backward (s : State) («at» : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge s b with
  | .refused r => refuse { s, effects := [], «at» } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» } ti target b
    (st.s, st.effects)

def restartOut (s : State) («at» : Core.Time) : Restart → State × List Effect
  | .refused status code words => refuse { s, effects := [], «at» } status code words
  | .nothing => (s, [])
  | .rehold ti start since =>
    let t := s.tasks.getD ti default
    let step := (stepAt t t.«at»).1
    let st := mootOwed { s, effects := [], «at» } (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
      Core.EntrySuperseded
    let st := forgetRunningAgent st t.id
    let st := waitAgent st t step start since
    (st.s, st.effects)
  | .reowe o lost =>
    let st := keepLost { s, effects := [], «at» } lost
    let st := owe st EffectOweEntry o
    (st.s, st.effects)
  | .resend o =>
    let st := (emit { s, effects := [], «at» } { (default : Effect) with kind := EffectOweEntry, owe := { o with resent := true } }).2
    (st.s, st.effects)
  | .enter ti fresh reason =>
    let st := Plant.enter { s, effects := [], «at» } (s.tasks.getD ti default) false default reason default fresh
    (st.s, st.effects)
  | .stopped o lost limit =>
    let st := keepLost { s, effects := [], «at» } (some lost)
    let st := (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeRestartsStopped, task := o.task, place := o.place, role := o.role,
        phase := o.phase, why := restartsStoppedWords s.issue o limit } }).2
    (st.s, st.effects)
  | .awaitChildren ti reason =>
    let t := s.tasks.getD ti default
    let step := (stepAt t t.«at»).1
    let st := Workflow.awaitChildren { s, effects := [], «at» } ti t false default
      { (default : Notice) with phase := step.phase, role := step.role, why := reason } reason
    (st.s, st.effects)

def retry (s : State) («at» : Core.Time) (r : Retry) : State × List Effect := restartOut s «at» (retryJudge s «at» r)

def workerLost (s : State) («at» : Core.Time) (w : WorkerLost) : State × List Effect :=
  restartOut s «at» (workerLostJudge s «at» w)

/-- **The plant**: the copy's `step`, with the events whose handlers change (a report, a pull request event, a settle, a
sign-off, a move back, a retry and a lost worker) answered by the functions above; every other event is the copy's. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else if e.kind == EventBackward then backward s e.«at» e.backward
  else if e.kind == EventRetry then retry s e.«at» e.retry
  else if e.kind == EventWorkerLost then workerLost s e.«at» e.workerLost
  else Workflow.step s e

end Plant

/-! ## The rule -/

/-- Whether the effect `e` ends the run of task `id`'s owner's acceptance at `place`. -/
def endsAcceptance (id : String) (place : Int64) (e : Effect) : Bool :=
  e.kind == EffectEndStep && e.step.task == id && e.step.place == place && e.step.role == Architect

/-- The rule's premise: the report `r` fails the step of its task `r.task`, which `s` holds, and names a place before
that task's own to return to: the owner's acceptance of the task's line. -/
def ReturnsIntoAcceptance (s : State) (r : Report) : Prop :=
  (taskOf s.tasks r.task).2 = true ∧ r.verdict = VerdictFail ∧ 0 < r.returnTo ∧
    r.returnTo < (taskOf s.tasks r.task).1.«at» ∧ (stepAt (taskOf s.tasks r.task).1 r.returnTo).1.phase = Accepting

/-- **The rule** at the state `s` and the report `r` given at `at_`: where `r` returns its task into the owner's
acceptance (`ReturnsIntoAcceptance`), the task stands there after the step `f`. It stands at that place, running, and
waits for nothing, and no effect of the step ends the run of that acceptance. A completion of that acceptance's row,
an earlier visit's sign-off, moves it nowhere: it waits for a sign-off of this visit. -/
def StandsReturned (f : State → Event → State × List Effect) (s : State) (at_ : Core.Time) (r : Report) : Prop :=
  ReturnsIntoAcceptance s r →
    (taskOf (f s (NewReport at_ r)).1.tasks r.task).1.«at» = r.returnTo ∧
      (taskOf (f s (NewReport at_ r)).1.tasks r.task).1.state = TaskRunning ∧
      (taskOf (f s (NewReport at_ r)).1.tasks r.task).1.wait = "" ∧
      (f s (NewReport at_ r)).2.any (endsAcceptance r.task r.returnTo) = false

/-! ## The state of Go's `TestAReturnIntoASignedOffAcceptanceLeavesTheTaskThere` -/

/-- Go's `acceptTesterLine`: the implementer, the owner's acceptance, the tester. -/
def acceptTesterLine : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/implementer",
                               implements := true },
   { (default : LineStep) with phase := Accepting, role := Architect, claim := "LEG-1/architect", owner := true },
   { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester" }]

/-- Go's `testedPastAcceptance`, the acceptance's row completed at `signedAt`: task `a` of LEG-7, on a plan that does
not attest, running at its tester's place 3, the tester's first entry given. With `signedAt` 150 the owner signed the
acceptance at place 2 off on the earlier visit, and that sign-off stands; with `signedAt` 0 no sign-off is on record. -/
def pastAcceptance (signedAt : Core.Time) : State := { (default : State) with
  issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", movedAt := 160,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
  tasks := [{ (default : Task) with id := "a", line := acceptTesterLine, «at» := 3, state := TaskRunning }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "LEG-7/implementer", entry := 1,
                                  given := true },
           { (default : Run) with task := "a", place := 2, role := Architect, claim := "LEG-1/architect" },
           { (default : Run) with task := "a", place := 3, role := Tester, claim := "LEG-7/tester", entry := 1,
                                  given := true }],
  rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, claim := "LEG-7/implementer",
                                  commit := "h2", record := "rec-impl", version := 1,
                                  report := "{\"head\":\"h2\",\"note\":\"done\"}", session := "s-impl",
                                  completed := 100 },
           { (default : Row) with task := "a", place := 2, role := Architect, completed := signedAt }] }

/-- The tester's fail at `h2`, naming the acceptance, place 2, to return to (Go's `returnedToAcceptance`). -/
def failToAcceptance : Report := { (default : Report) with
  key := "tester-fail-to-acceptance", claim := "LEG-7/tester", role := Tester, task := "a", generation := 3,
  serving := 3, entry := 1, commit := "h2", verdict := VerdictFail, summary := "tests fail",
  body := "{\"head\":\"h2\",\"verdict\":\"fail\"}", record := "rec-test", version := 1, session := "s-tester",
  returnTo := 2 }

/-! ## The proofs -/

/-- **The copy meets the rule** at the witness, the acceptance signed off on the earlier visit, and at its control,
no sign-off on record: the tester's fail returns `a` into its acceptance, where it stands, running with no wait, and no
effect ends the acceptance's run. -/
theorem copy_meets :
    StandsReturned step (pastAcceptance 150) 200 failToAcceptance ∧
      StandsReturned step (pastAcceptance 0) 200 failToAcceptance := by
  unfold StandsReturned ReturnsIntoAcceptance
  decide +kernel

/-- **The rule refutes the plant** at the witness. -/
theorem refutes : ¬ StandsReturned Plant.step (pastAcceptance 150) 200 failToAcceptance := by
  unfold StandsReturned ReturnsIntoAcceptance
  decide +kernel

/-- Why: at the witness `a` stands at its tester, not signed off, and the acceptance's row holds the earlier visit's
sign-off. The plant's step reads that sign-off as this visit's: its settle moves `a` on to its tester again (place 3),
ending the acceptance's run, and the row keeps the completion. The copy's entry clears the completion, so `a` stays at
its acceptance. -/
theorem differs :
    ((pastAcceptance 150).tasks.getD 0 default).«at» = 3 ∧
      (rowAt (pastAcceptance 150).rows "a" 2 Architect).completed = 150 ∧
      ((Plant.step (pastAcceptance 150) (NewReport 200 failToAcceptance)).1.tasks.getD 0 default).«at» = 3 ∧
      (Plant.step (pastAcceptance 150) (NewReport 200 failToAcceptance)).2.any (endsAcceptance "a" 2) = true ∧
      (rowAt (Plant.step (pastAcceptance 150) (NewReport 200 failToAcceptance)).1.rows "a" 2 Architect).completed =
        150 ∧
      ((step (pastAcceptance 150) (NewReport 200 failToAcceptance)).1.tasks.getD 0 default).«at» = 2 ∧
      (rowAt (step (pastAcceptance 150) (NewReport 200 failToAcceptance)).1.rows "a" 2 Architect).completed = 0 := by
  decide +kernel

/-- **Control**: the same state with no sign-off on record, the acceptance's row not completed. The fail returns `a`
into its acceptance there too, and the plant and the copy give the same state and effects: the plant differs only where
the row of the acceptance a task enters holds an earlier visit's sign-off. -/
theorem control :
    ReturnsIntoAcceptance (pastAcceptance 0) failToAcceptance ∧
      (rowAt (pastAcceptance 0).rows "a" 2 Architect).completed = 0 ∧
      Plant.step (pastAcceptance 0) (NewReport 200 failToAcceptance) =
        step (pastAcceptance 0) (NewReport 200 failToAcceptance) := by
  unfold ReturnsIntoAcceptance
  decide +kernel

/-! ## The rejoin half: the state of Go's `TestARejoinedAcceptanceWaitsForAFreshSignOff` -/

/-- Go's start state in `TestARejoinedAcceptanceWaitsForAFreshSignOff`, with `c`'s acceptance row completed at
`signedAt`. The plan attests. `a` implements and passed at `a2`. `c`'s only step is the owner's acceptance; it needs
`a` and passed on its first join, which holds `a` at `a1`. With `signedAt` 150 the owner signed `c`'s acceptance off
before the rejoin; with `signedAt` 0 no sign-off is on record. -/
def rejoinStart (signedAt : Core.Time) : State := { (default : State) with
  issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true, movedAt := 100,
  tasks := [{ (default : Task) with
              id := "a",
              line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i",
                                                   implements := true, type := TypeImplementation }],
              «at» := 1, state := TaskPassed, pass := 1, passedHead := "a2", joinedHead := "a2",
              joinedInputs := [{ key := "head:a", head := "a2" }] },
            { (default : Task) with
              id := "c",
              line := [{ (default : LineStep) with phase := Accepting, role := Architect, claim := "LEG-1/architect",
                                                   owner := true }],
              «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "a1", joinedHead := "a1",
              joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
           { (default : Run) with task := "c", place := 1, role := Architect, claim := "LEG-1/architect" }],
  rows := [{ (default : Row) with task := "c", place := 1, role := Architect, completed := signedAt }] }

/-- `c`'s join as it lands: `a` at `a2`. -/
def cJoin : List Input := [{ key := "a", head := "a2" }]

/-- The state the engine's join of task `id` leaves: `id`'s wait gone, its join holding `inputs` at the head `head`
(Go's `with(rejoined, …)` in the test). -/
def joinLanded (s : State) (id head : String) (inputs : List Input) : State :=
  { s with tasks := s.tasks.map fun t =>
      if t.id == id then { t with wait := "", joinedHead := head, joinedInputs := inputs } else t }

/-- Task `id` as the step `f`'s settle at `at_` of `s` leaves it. -/
def settledTask (f : State → Event → State × List Effect) (s : State) (at_ : Core.Time) (id : String) : Task :=
  (taskOf (f s (NewSettle at_)).1.tasks id).1

/-- The state after the step `f`'s settle at `at_` of `s`, once the join of task `id` lands (`joinLanded`). -/
def landed (f : State → Event → State × List Effect) (s : State) (at_ : Core.Time) (id head : String)
    (inputs : List Input) : State :=
  joinLanded (f s (NewSettle at_)).1 id head inputs

/-- The rejoin rule's premise: the step `f`'s settle at `at_` of `s` rejoins task `id` into its owner's acceptance.
Afterwards `id` stands at a place of its line whose step is the owner's acceptance, running and waiting for its join,
and the settle asks that join. -/
def RejoinsIntoAcceptance (f : State → Event → State × List Effect) (s : State) (at_ : Core.Time) (id : String) :
    Prop :=
  (taskOf (f s (NewSettle at_)).1.tasks id).2 = true ∧
    (stepAt (settledTask f s at_ id) (settledTask f s at_ id).«at»).1.phase = Accepting ∧
    (settledTask f s at_ id).state = TaskRunning ∧ (settledTask f s at_ id).wait = WaitJoin ∧
    (f s (NewSettle at_)).2.any (fun e => e.kind == EffectJoin && e.join.task == id) = true

/-- **The rejoin rule** at the state `s`: where the step `f`'s settle at `at1` rejoins task `id` into its owner's
acceptance (`RejoinsIntoAcceptance`), the settle at `at2`, once that join lands holding `inputs` at `head`, leaves
`id` at that acceptance. It stands at the same place, running, and waits for nothing, and no effect ends the run of
that acceptance. A completion of the acceptance's row from before the rejoin, an earlier visit's sign-off, moves it
nowhere: it waits for a sign-off of this visit. -/
def RejoinStands (f : State → Event → State × List Effect) (s : State) (at1 at2 : Core.Time) (id head : String)
    (inputs : List Input) : Prop :=
  RejoinsIntoAcceptance f s at1 id →
    (settledTask f (landed f s at1 id head inputs) at2 id).«at» = (settledTask f s at1 id).«at» ∧
      (settledTask f (landed f s at1 id head inputs) at2 id).state = TaskRunning ∧
      (settledTask f (landed f s at1 id head inputs) at2 id).wait = "" ∧
      (f (landed f s at1 id head inputs) (NewSettle at2)).2.any
        (endsAcceptance id (settledTask f s at1 id).«at») = false

/-- **The copy meets the rejoin rule** at the witness, `c`'s acceptance signed off before the rejoin, and at its
control, no sign-off on record: the settle rejoins `c` into its acceptance, and once its join lands at `a2` the next
settle leaves `c` there, running with no wait, and ends no run of its acceptance. -/
theorem copy_meets_rejoin :
    RejoinStands step (rejoinStart 150) 200 300 "c" "a2" cJoin ∧
      RejoinStands step (rejoinStart 0) 200 300 "c" "a2" cJoin := by
  unfold RejoinStands RejoinsIntoAcceptance
  decide +kernel

/-- **The rejoin rule refutes the plant** at the witness. -/
theorem refutes_rejoin : ¬ RejoinStands Plant.step (rejoinStart 150) 200 300 "c" "a2" cJoin := by
  unfold RejoinStands RejoinsIntoAcceptance
  decide +kernel

/-- Why: the copy's rejoin clears the completion of `c`'s acceptance row and the plant's keeps it. Once the join
lands, the plant's settle reads that completion as a sign-off of this visit: `c`'s steps pass, and the run of its
acceptance ends. The copy's settle leaves `c` running at its acceptance. -/
theorem differs_rejoin :
    (rowAt (step (rejoinStart 150) (NewSettle 200)).1.rows "c" 1 Architect).completed = 0 ∧
      (rowAt (Plant.step (rejoinStart 150) (NewSettle 200)).1.rows "c" 1 Architect).completed = 150 ∧
      stepsPassed (settledTask Plant.step (landed Plant.step (rejoinStart 150) 200 "c" "a2" cJoin) 300 "c") = true ∧
      (Plant.step (landed Plant.step (rejoinStart 150) 200 "c" "a2" cJoin) (NewSettle 300)).2.any
        (endsAcceptance "c" 1) = true ∧
      (settledTask step (landed step (rejoinStart 150) 200 "c" "a2" cJoin) 300 "c").state = TaskRunning := by
  decide +kernel

/-- **Control**: with no sign-off on record (`c`'s acceptance row not completed), the plant and the copy give the same
state and effects at the settle that rejoins `c` and at the settle after its join lands. At the witness, the owner's
sign-off of this visit after the join lands moves `c` on in the copy: its steps pass, and its acceptance's run ends
(Go's own control in the test). So the copy's task is not one that can never move. -/
theorem control_rejoin :
    (rowAt (rejoinStart 0).rows "c" 1 Architect).completed = 0 ∧
      Plant.step (rejoinStart 0) (NewSettle 200) = step (rejoinStart 0) (NewSettle 200) ∧
      Plant.step (landed step (rejoinStart 0) 200 "c" "a2" cJoin) (NewSettle 300) =
        step (landed step (rejoinStart 0) 200 "c" "a2" cJoin) (NewSettle 300) ∧
      stepsPassed (taskOf (step (landed step (rejoinStart 150) 200 "c" "a2" cJoin) (NewSignOff 310 "c")).1.tasks
        "c").1 = true ∧
      (step (landed step (rejoinStart 150) 200 "c" "a2" cJoin) (NewSignOff 310 "c")).2.any
        (endsAcceptance "c" 1) = true := by
  decide +kernel

/-- info: 'Workflow.Faults.SignOffStaleVisit.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets
/-- info: 'Workflow.Faults.SignOffStaleVisit.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffStaleVisit.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.SignOffStaleVisit.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.SignOffStaleVisit.copy_meets_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_meets_rejoin
/-- info: 'Workflow.Faults.SignOffStaleVisit.refutes_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rejoin
/-- info: 'Workflow.Faults.SignOffStaleVisit.differs_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs_rejoin
/-- info: 'Workflow.Faults.SignOffStaleVisit.control_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_rejoin

end Workflow.Faults.SignOffStaleVisit
