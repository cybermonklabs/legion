import Cores.Workflow.ProgressStalls

/-!
# ProgressLinkedRejection: row 8's linked half, s2's rule as a plant of the whole step, refuted by its facts

INFRA-6532 R12, row 8 of the model-coverage report, its linked-rejection half (the draft's section 5; row8-check.md,
case (b1)). At s2 (324e7d84) a linked pull request's rejection was judged on the task's own reviewer row: for an
integration task `c` (implements nothing, reviews then merges, needs `a`) whose own row holds the reviewer's approval
while the linked pull request #13 requests changes, `rejectedAttestation` wrote a fail of `a`, whose own pull request
merged to main, without asking whether `a` is on main, and `returnAttested` held `c` waiting for attestation without
returning `a` (not `revocable`). Row8Check's fix (5b3f7bdd) refuses that failure as main's and tells the reviewer.

The plant puts s2's rule back as a whole step. It copies, word for word from 324e7d84, the s2 functions the fix
changed on the report's path: `onMainFailure` (with `failedOnceKept`) and `attestationOf` (s2's, also without the fix's
refusals of a failure of the task's own merged work and of an implementation with no pull request, which `b1` does not
reach), `tellLateReview`, `rejectedAttestation`, and `settleRound`'s silence after a rejection that returns nothing.
`report` is their only caller (`Step.lean:679`, `:729`, `:754`; `settleRound` is the only caller of
`rejectedAttestation` and `tellRejection`, `:452`, `:455`), so this module copies #10082's `report` (`Step.lean:601-767`)
and `settleRound` (`:446-467`) over those functions as parameters (`reportWith`, `settleRoundWith`) and `step` over its
`report` (`stepRep`); over the copy's functions they are the copy's (`reportWith_copy`, `settleRoundWith_copy`,
`stepRep_copy`), and the plant `stepWith` is `stepRep` over s2's. The fix's other changes (`settleAttestations`' and
`pullRequestEvent`'s guards on a task whose own pull request merged to main) are left as the copy has them: they read
only such a task, which `c` is not.

On b66fed97 the plant's run from (b1) looped and did not stall: the stale-evidence rerun (a SHARED fix, LEGION
2026-12-18 07:39Z) rejoined `c` after each fresh fail, so every state of the loop had a next move and that module
witnessed the loop (`round1`, `round2`, `each_round_has_a_move`). #10082's settle has no stale-evidence rerun
(`Step.lean:469-509` rejoins a waiting attester only where its row failed or its join is stale), so the report's
settle leaves `c` waiting at its merge's gate with its read due, never in the loop's rejoined state (`Rejoined 1`):
those theorems are dropped, and the run stalls, as on the copy before the rerun. The facts are row8-check.md's from
case (b1) (`b1`, its fixture with the running steps known and `c`'s reviewer's run open): the reviewer's report
(`acts1`), then the read's answer the first fact asks (`acts2`, main's rule E1, `EngineWrite.readAnswer`), each closed
by `Settle` and `AgentAvailable`.

- `planted1_waits`: s2's rule on the reviewer's report writes the fail of `a` and leaves `c` waiting for attestation,
  its read due (M4); the state keeps `Inv` and `Kept`.
- `refutes : ¬ FactKeepsProgress stepWith`: from `planted1`, the read's answer leaves `c` open with no next move
  (`stuck`). `run_refutes : ¬ RunKeepsProgress stepWith`: the same over the run of both facts from `b1`.
- `planted2_staleOwnEvidence`: the stall is the configuration of the SHARED stall `StaleOwnEvidence`
  (`ProgressClose.lean`; after-cutover PR: stale evidence): `c`'s own evidence for `a` is the fail the planted rule
  wrote, at `a`'s current passed head, and #10082 never runs `c`'s review again for it. The plant leads into it: the
  copy writes no such fail (`control_reviewRoundOpen`).
- `control_reviewRoundOpen`: the copy's step on the reviewer's report writes no fail of `a`, tells the reviewer that
  the failure is main's and opens the round (`tellRejection`, `openRound`), and leaves `c` idle at its review with its
  report taken. On b66fed97 the round's notice was `c`'s next move (M7); #10082 has no round notice (a SHARED fix:
  `NoticeOwed` has no `reviewRound`), so the copy's result is the configuration of the SHARED stall `ReviewRoundOpen`
  (`ProgressClose.lean`), and the same fact refutes guarantee 1 for the copy's step (`Stalls`, `ProgressStalls.lean`).

The historical assertions below require a linked rejection to coexist with an own approval. `linkedRoundDecision`
now requires both decisions to agree with the completed verdict, and `reviewRound` returns an own rejection before
examining links. Thus the current round judge does not reach the planted rejection on the historical input.
-/

namespace Workflow.Faults.ProgressLinkedRejection

open Workflow Workflow.Progress

/-! ## The plant: the s2 rule (324e7d84) -/

/-- s2's `failedOnceKept` (`Attest.lean` at 324e7d84). -/
def failedOnceKeptS2 (s : State) (t : Task) (entry : Int64) (kept : List Attestation) : List String :=
  failedInputs { s with evidence := kept.foldl putAttestation s.evidence } t t.«at» entry

/-- s2's `onMainFailure` (`Attest.lean:386-388` at 324e7d84): only a task that implements nothing, on the inputs the
kept evidence fails. -/
def onMainFailureS2 (s : State) (t : Task) (entry : Int64) (kept : List Attestation) : Bool :=
  let failed := failedOnceKeptS2 s t entry kept
  !implements t && !failed.isEmpty && failed.all fun id => onMainByOwnPullRequest (taskOf s.tasks id).1

/-- s2's `attestationOf` (`Attest.lean:390-423` at 324e7d84). -/
def attestationOfS2 (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (place : Int64)
    (current late : Bool) : List Attestation × String × String := Id.run do
  if !current || !s.attests || !isStepPlace t place then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t place
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved then
    return ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else if inputs.length == 0 && !(stepAt t place).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t place
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != place || read.entry != entry.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  let kept := attestationsKeptAt s t row entry r place
  let atPlace := { t with «at» := place }
  if onMainFailureS2 s atPlace entry.entry kept then
    return ([], "FAILED_INPUTS_ON_MAIN", onMainWords t.id (failedOnceKeptS2 s atPlace entry.entry kept))
  return (kept, "", "")

/-- s2's `tellLateReview` (`Attest.lean:448-464` at 324e7d84): it tells the implementer of each failed input, whether
or not the input is revocable. -/
def tellLateReviewS2 (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  for id in failedInputs st.s t t.«at» entry do
    let (input, _) := taskOf st.s.tasks id
    let place := lastImplementation input
    if place == 0 then
      continue
    let role := (stepAt input place).1.role
    let (run, ok) := lastRunOfRole st.s.runs id role
    if !ok then
      continue
    st := (emit st { (default : Effect) with
      kind := EffectLateReview
      late := { claim := run.claim, role, task := id, reviewed := t.id, report := carried,
                reviewHead := row.decision.head, reviewBody := row.decision.body } }).2
  return st

/-- s2's `rejectedAttestation` (`Review.lean:386-412` at 324e7d84): it reads the reviewer's own row, never the rejected
pull request, and writes a fail of the one input it attests without asking whether that input is on main. -/
def rejectedAttestationS2 (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  if implements t then
    return (true, st)
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length > 0 && decided then
    for id in failed do
      let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
      let (input, _) := taskOf st.s.tasks id
      if a.readHead != row.decision.head || a.sourceHead != input.passedHead then
        return (false, st)
    return (true, st)
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  stepID := entry.stepID,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- `settleRound` (`Step.lean:446-467`) over the rejection's judge `rejected` and what a rejection that returns nothing
tells, `tell`: the copy's are `rejectedAttestation` and `tellRejection` (`settleRoundWith_copy`); s2's (324e7d84) are
`rejectedAttestationS2` and nothing (its `return st`). Every exit that moves no task opens the round (`openRound`,
LEGION 2026-12-17 23:07Z, case (ii)), a later rule than row 8's, which the plant keeps. -/
def settleRoundWith (rejected : Stepping → Task → Row → Bool × Stepping)
    (tell : Stepping → Task → Row → Nat → String → Stepping) (st : Stepping) (ti : Nat) (row : Row)
    (by_ : String) («at» : Core.Time) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (returnTo : Int64) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tell st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejected st t row
    st := st'
    if !returns then
      return roundOpens (tell st t row r.other by_) ti by_
    if reviewRerun t then
      st := clearReruns st ti
    return returnWork st ti returnTo carried r.body ended worked
  else if r.outcome == .roundApproved then
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    if reviewRerun t then
      return rerunPassed st ti row.place worked
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- s2's rule in `settleRound`: s2's rejection judge, and a rejection that returns nothing tells no one (s2's
`return st`, `Step.lean:414-415` at 324e7d84). -/
def settleRoundS2 : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Int64 → Stepping :=
  settleRoundWith rejectedAttestationS2 fun st _ _ _ _ => st

theorem settleRoundWith_copy :
    settleRoundWith rejectedAttestation tellRejection =
      (fun st ti row by_ at_ c n w rt => settleRound st ti row by_ at_ c n w rt) := rfl

/-- `report` (`Step.lean:601-767`) over `attOf`, `tellLate` and `round` in place of `attestationOf`, `tellLateReview` and
`settleRound` (`reportWith_copy`). -/
def reportWith (attOf : State → Task → Row → Run → Report → Int64 → Bool → Bool → List Attestation × String × String)
    (tellLate : Stepping → Nat → Int64 → Handoff → Row → Stepping)
    (round : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Int64 → Stepping)
    (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
  if !rerun && reported == stands && !reportPlaced s t place r then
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
  let (kept, code, words) := attOf s t row entry r attestingPlace current lateReview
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
    st := tellLate st ti run.entry carried row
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
    st := if rerun then rerunPassed st ti place worked else moveOn st ti carried ended worked
  else if phase == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if phase == Testing || phase == StepPhase then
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
    st := round (clearRound st ti).2 ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleAnsweredRound st (roundSubject s.issue t.id) answeredRound
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

  settleAnsweredRound (st : Stepping) (subject : String) (answeredRound : Core.EffectID) : State × List Effect :=
    let st := settleAttestations st
    let st := if answeredRound == 0 then st else
      (emit st { (default : Effect) with
        kind := EffectClose
        close := { kind := ObligationRound, subject, episode := answeredRound, outcome := Core.Answered } }).2
    (st.s, st.effects)

theorem reportWith_settleStep_copy : reportWith.settleStep = report.settleStep := rfl

theorem reportWith_copy :
    reportWith attestationOfAt tellLateReview
      (fun st ti row by_ at_ c n w rt => settleRound st ti row by_ at_ c n w rt) = report := rfl

/-- `step` (`Step.lean:1024-1035`) over `rep` in place of `report`, the only caller of `attestationOf`, `tellLateReview`
and `settleRound`. -/
def stepRep (rep : State → Core.Time → Report → State × List Effect) (s : State) (e : Event) :
    State × List Effect :=
  if e.kind == EventReport then rep s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestStep s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

theorem stepRep_copy : stepRep report = step := by
  funext s e
  rfl

/-- The planted step: the copy's step with s2's `attestationOf`, `tellLateReview`, `rejectedAttestation` and its
silence after a rejection that returns nothing in place of the copy's. -/
def stepWith : State → Event → State × List Effect :=
  stepRep (reportWith attestationOfS2 tellLateReviewS2 settleRoundS2)

/-! ## The state of row8-check.md's case (b1) -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, passed at `a1`, its own pull request merged to main at `a1`. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestMerged, pullHead := "a1" }

/-- `c`: implements nothing, needs `a`, reviews (attesting) then merges; its join took `a1` into `c1`, its own pull
request #12 open at `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

/-- `c`'s own pull request #12, the issue's. -/
def ownPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := "clean" }

/-- The linked pull request #13, open, with changes requested at `l1`. -/
def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := "clean",
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "l1", body := "L: fix this" } }

/-- `c`'s reviewer's run at place 1, open in the issue's generation. -/
def reviewerRun : OpenRun :=
  { generation := 3, task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, retroOpen := false }

/-- Case (b1): `c`'s reviewer row holds the reviewer's own approval at `c1`, the linked pull request requests changes,
`a` merged to main; `c`'s reviewer's report is owed. -/
def b1 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, pullRequest := ownPull, tasks := [aTask, cTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "c", place := 1, role := Reviewer,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "review body" } }],
    linked := [linkedRejected], openRuns := [reviewerRun] }

/-- `c`'s reviewer's completion at `c1`, naming no task. -/
def reviewerReport : Report :=
  { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", verdict := VerdictPass, summary := "review", body := "{\"review\":1}", record := "rec-rev",
    version := 1, session := "s-rev" }

/-- The reviewer's report, the first fact's one event. -/
def reported : Event := NewReport 200 reviewerReport

/-- The first fact: the reviewer's report; then its close. -/
def acts1 : List Act := [.event reported]

/-- What the read of `c`'s head that the first fact asks answers: `a` at `a1` and `c`'s own head `c1`. -/
def answer : List Input := [{ key := "a", head := "a1" }, { key := "head:c", head := "c1" }]

/-- The digest of the inputs the read of `c1` compared, which the engine writes beside its answer (`readKey`). -/
def digest : String := "digest-c"

/-- The engine's write of the read's answer into `c` (E1, `answeredTask`). -/
def readOf (s : State) : State := withTask s 1 (answeredTask s (s.tasks.getD 1 default) answer digest "c-c")

/-- The second fact: the read's answer; then its close. -/
def acts2 (s : State) : List Act := [.write (readOf s)]

/-- The state the first fact leaves with the plant. -/
def planted1 : State := factOf stepWith b1 acts1 210 [] []

/-- The state the second fact leaves with the plant. -/
def planted2 : State := factOf stepWith planted1 (acts2 planted1) 300 [] []

/-- The first fact with the copy's step. -/
def copied1 : State := factOf step b1 acts1 210 [] []

/-- The plan's needs: `a` below `c`. -/
def rank (id : String) : Nat := if id == "c" then 1 else 0

/-! ## The run: the reviewer's report, then the read's answer -/

/-- A fact's close leaves an issue that wants agents with an open task that has no next move: `FactKeepsProgress`
fails for the step. -/
theorem refute_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act} {at_ : Core.Time}
    {mid post : List Act} (hI : Inv s) (hK : Progress.Kept s) (hA : FactActs stepFn at_ mid post s [] acts)
    (hout : (factOf stepFn s acts at_ mid post).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid post).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid post) t) : ¬ FactKeepsProgress stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid post (invL_of hI) hK (factActsL_of hA) (fun _ _ _ => trivial)).2.2 hout
    t ⟨hm, hf⟩)

theorem b1_inv : Inv b1 := by inv_dec rank

/-- `b1` has no evidence, so it keeps `Kept`. -/
theorem b1_kept : Progress.Kept b1 := Progress.kept_empty rfl

/-- Before the first fact `c` has a next move: its reviewer's report is owed (M3). -/
theorem b1_report (reaches : Notice → Prop) : NextMove reaches b1 (b1.tasks.getD 1 default) :=
  .report (by decide +kernel) (by decide +kernel)

theorem acts1_plant : FactActs stepWith 210 [] [] b1 [] acts1 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem acts1_copy : FactActs step 210 [] [] b1 [] acts1 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- s2's rule on the first fact: the report writes a fail of `a`, whose own pull request merged to main, from `c`'s
own row's approval; `a` is not returned (`revocable`) and stands as on main (finished); `c` waits for attestation, its
reviewer's run ends, and the reads of `c`'s head and of `a`'s are asked, so `c` has a next move after the first fact
(M4), and the state keeps `Inv` and `Kept`. -/
theorem planted1_waits (reaches : Notice → Prop) :
    (stepWith b1 reported).2.map (·.kind) = [EffectEndStep, EffectReadInputs, EffectReadInputs] ∧
      planted1.evidence.map (fun a => (a.task, a.verdict)) = [("a", VerdictFail)] ∧
      Finished (planted1.tasks.getD 0 default) = true ∧
      (planted1.tasks.getD 1 default).wait = WaitAttestation ∧ Inv planted1 ∧ Progress.Kept planted1 ∧
      NextMove reaches planted1 (planted1.tasks.getD 1 default) :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by unfold planted1; inv_dec rank,
    by decide +kernel, .read (by decide +kernel) (by decide +kernel)⟩

/-- The read's answer is a write of the engine of a read due that its guard takes (`ReadAnswerOK`: of `c`'s joined
head, the join ready, the answer `a` at the head the read expects and `c`'s own head, the pull request at the joined
head), which leaves the loader's contract, no hold and the running steps as they were. -/
theorem acts2_plant : FactActs stepWith 300 [] [] planted1 [] (acts2 planted1) := by
  refine ⟨trivial, [], [], .readAnswer planted1 1 answer digest "c-c" (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- With the plant, after the read's answer `c` is open and has no next move, whatever notices reach: it waits for
attestation, so it is neither idle nor waiting for its agent or a join; the read of its head stands, so none is due;
`a`, its one input and the other task, stands as on main, and no other task attests. Its gate needs a pass of `a` by
`c`, and `c`'s evidence holds a fail of `a` that no rule of #10082 returns, rejoins or tells. -/
theorem stuck (reaches : Notice → Prop) :
    planted2.outOfWorkflow = false ∧ planted2.tasks.getD 1 default ∈ planted2.tasks ∧
      Finished (planted2.tasks.getD 1 default) = false ∧
      (planted2.tasks.getD 1 default).id = "c" ∧ (planted2.tasks.getD 1 default).wait = WaitAttestation ∧
      ¬ NextMove reaches planted2 (planted2.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 8's linked rule refutes guarantee 1 (`FactKeepsProgress`, `ProgressStated.lean`): the read's answer, one fact
from the state the reviewer's report left, which keeps the invariant and `Kept`, leaves `c` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  obtain ⟨-, -, -, -, hI, hK, -⟩ := planted1_waits (fun _ => True)
  exact refute_of hI hK acts2_plant hout hm hf hn

/-- The same over the run of row8-check.md's two facts from case (b1), which keeps the invariant and `Kept`: the
reviewer's report, then the read's answer (`RunKeepsProgress`, `ProgressStated.lean`). -/
theorem run_refutes : ¬ RunKeepsProgress stepWith := by
  intro h
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact hn (h (fun _ => True) b1 [(acts1, 210, [], []), (acts2 planted1, 300, [], [])] (invL_of b1_inv) b1_kept
    ⟨factActsL_of acts1_plant, factActsL_of acts2_plant, trivial⟩ 2 (by decide) (by decide) (fun _ _ _ => trivial)
    hout _ ⟨hm, hf⟩)

/-- The planted stall is the configuration of the SHARED stall `StaleOwnEvidence` (`ProgressClose.lean`): `c`, open,
waiting at its gate, implements nothing and is not on main, `a` passed at a recorded head, and `c`'s own evidence for
`a` is a fail at `a`'s current passed head (`FailAtHead`). #10082's settle never runs `c`'s review again for it (the
stale-evidence rerun is absent); s2's rule is what writes that fail. -/
theorem planted2_staleOwnEvidence : Close.StaleOwnEvidence planted2 := by decide +kernel

/-- The control, restated for #10082: the copy's step (row 8 fixed) meets the first fact's contract; on the reviewer's
report it writes no fail of `a`, tells the reviewer that the failure is main's (`tellRejection`, a role message), opens
the round (`openRound`) and asks `a`'s read. `c` stays idle at its reviewing step, its run open and its report taken:
the configuration of the SHARED stall `ReviewRoundOpen` (`ProgressClose.lean`). On b66fed97 the round's notice was its
next move (M7); #10082 owes no round notice, so the copy's result leaves `c` with no next move, and the same fact is a
control of that stall (`Stalls`, `ProgressStalls.lean`): it refutes guarantee 1 for the copy's step. -/
theorem control_reviewRoundOpen :
    FactActs step 210 [] [] b1 [] acts1 ∧
      (step b1 reported).2.map (·.kind) = [EffectRoleMessage, EffectOpen, EffectReadInputs] ∧
      (step b1 reported).2.any (fun f => f.kind == EffectOpen && f.«open».kind == ObligationRound) = true ∧
      copied1.evidence.map (fun a => (a.task, a.verdict)) = [("a", VerdictRead)] ∧
      Close.ReviewRoundOpen copied1 (copied1.tasks.getD 1 default) ∧
      Stalls.Stalls b1 acts1 210 [] [] (copied1.tasks.getD 1 default) :=
  ⟨acts1_copy, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨b1_inv, b1_kept, acts1_copy, by decide +kernel, by decide +kernel, by decide +kernel,
      fun _ => Stalls.idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩⟩

/-- info: 'Workflow.Faults.ProgressLinkedRejection.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ProgressLinkedRejection.run_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_refutes
/--
info: 'Workflow.Faults.ProgressLinkedRejection.planted2_staleOwnEvidence' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms planted2_staleOwnEvidence
/--
info: 'Workflow.Faults.ProgressLinkedRejection.control_reviewRoundOpen' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_reviewRoundOpen

end Workflow.Faults.ProgressLinkedRejection
