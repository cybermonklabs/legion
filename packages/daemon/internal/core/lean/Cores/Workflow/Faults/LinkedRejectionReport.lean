import Cores.Workflow.ProgressStalls
import Cores.Workflow.MergedFailureFrames
import Cores.Workflow.Faults.RefusingAttestation

/-!
# LinkedRejectionReport: row 8's linked half, s2's rule as a plant of the whole step, refuted by the report rule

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
`rejectedAttestation` and `tellRejection`, `:452`, `:455`), so this module copies the copy's `report` (`Step.lean:714-897`, with INFRA-3570 spec v129 R7's taking of a failure of work
on main: `recordMergedDefects`, `goesOnFailed`)
and `settleRound` (`:446-467`) over those functions as parameters (`reportWith`, `settleRoundWith`) and `step` over its
`report` (`stepRep`); over the copy's functions they are the copy's (`reportWith_copy`, `settleRoundWith_copy`,
`stepRep_copy`), and the plant `stepWith` is `stepRep` over s2's. `reportWith` also takes, as a parameter, the copy's
reading that the report alone decides a review GitHub does not decide (INFRA-3570 spec v135; LEGION 2026-12-20 18:41Z),
which s2 did not have: the plant decides no review by its report, so at `b1` it settles the round as s2 did. The fix's
other changes (`settleAttestations`' and `pullRequestEvent`'s guards on a task whose own pull request merged to main) are
left as the copy has them: they read only such a task, which `c` is not.

On b66fed97 the plant's run from (b1) looped and did not stall: the stale-evidence rerun (a SHARED fix, LEGION
2026-12-18 07:39Z) rejoined `c` after each fresh fail. #10082's settle left `c` waiting at its merge's gate on that fail
with its read due, and the run stalled. INFRA-3570's spec v129 R7 takes a failure of work on main as standing, and the
copy's settle, which the plant shares, moves `c` on past the fail of `a` once the read's answer lands, so the planted run
no longer stalls; `Faults/ProgressLinkedRejection` plants that settle without R7's move on and refutes it by the stall.
This module refutes s2's rule at the reviewer's report, by the report rule it breaks. The facts are
row8-check.md's from case (b1) (`b1`, its fixture with the running steps known and `c`'s reviewer's run open): the
reviewer's report (`acts1`), closed by `Settle` and `AgentAvailable`.

- `planted1_waits`: s2's rule on the reviewer's report writes the fail of `a` and leaves `c` waiting for attestation,
  its read due (M4); the state keeps `Inv` and `Kept`.
- `planted1_staleOwnEvidence`: that state is the configuration of the SHARED stall `StaleOwnEvidence`
  (`ProgressClose.lean`; after-cutover PR: stale evidence): `c`'s own evidence for `a` is the fail the planted rule
  wrote, at `a`'s current passed head. The copy writes no such fail (`control_movesOn`).
- `refutes : ¬ ValidReportAdvances stepWith` (`run_refutes`, the statement with its cases read from doc.go): at `b1`
  GitHub does not decide `c`'s review, `a` being on main (`ReviewOnMain`, `b1_review_onMain`), so R9's clause of a
  review its report alone decides says the report tells the reviewer once that the linked request decides nothing and
  moves `c` on (INFRA-3570 spec v135, "A review round"); the plant writes the fail, ends the reviewer's run and tells no
  one. Until spec v135 the clause was clause 36 (LEGION's reviewer tell of 2026-12-17 22:48Z: tell and open the round),
  and before R7 guarantee 1 (`FactKeepsProgress`).
- `control_movesOn`: the copy's step on the reviewer's report writes no fail of `a`, tells the reviewer once on
  `o/r#13` at `l1` that the request decides nothing, ends the reviewer's run passed and leaves `c` waiting at its next
  step's gate on `a`'s pass (the core's row8_b1). Until spec v135 the copy opened the round and left `c` idle at its
  review, the configuration of the SHARED stall `ReviewRoundOpen`; that stall no longer arises at `b1`.
-/

namespace Workflow.Faults.LinkedRejectionReport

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
def attestationOfS2 (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if !current || !s.attests || !isStepPlace t t.«at» then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved then
    return ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else if inputs.length == 0 && !(stepAt t t.«at»).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t t.«at»
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry || read.entry != r.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  let kept := attestationsKept s t row entry r
  if onMainFailureS2 s t entry.entry kept then
    return ([], "FAILED_INPUTS_ON_MAIN",
      Faults.RefusingAttestation.refusingOnMainWords t.id (failedOnceKeptS2 s t entry.entry kept))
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
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- `settleRound` (`Step.lean:446-467`) over the rejection's judge `rejected` and what a rejection that returns nothing
tells, `tell`: the copy's are `rejectedAttestation` and `tellRejection` (`settleRoundWith_copy`); s2's (324e7d84) are
`rejectedAttestationS2` and nothing (its `return st`). Every exit that moves no task opens the round (`openRound`,
LEGION 2026-12-17 23:07Z, case (ii)), a later rule than row 8's, which the plant keeps. -/
def settleRoundWith (rejected : Stepping → Task → Row → Bool × Stepping)
    (tell : Stepping → Task → Row → Nat → Stepping) (st : Stepping) (ti : Nat) (row : Row) (before : Round)
    («at» : Core.Time) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    let (returns, st') := rejected st t row
    st := st'
    if !returns then
      return openRound (tell st t row r.other) ti worked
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

/-- s2's rule in `settleRound`: s2's rejection judge, and a rejection that returns nothing tells no one (s2's
`return st`, `Step.lean:414-415` at 324e7d84). -/
def settleRoundS2 : Stepping → Nat → Row → Round → Core.Time → Handoff → Notice → StepRecord → Stepping :=
  settleRoundWith rejectedAttestationS2 fun st _ _ _ => st

theorem settleRoundWith_copy : settleRoundWith rejectedAttestation tellRejection = settleRound := by
  funext st ti row before at_ carried ended worked
  rfl

/-- `report` (`Step.lean:714-897`) over `attOf`, `tellLate` and `round` in place of `attestationOf`, `tellLateReview` and
`settleRound`, and over `decides` in place of its reading that the report alone decides the review (`githubDecides`
false, INFRA-3570 spec v135 and LEGION 2026-12-20 18:41Z), which s2 did not have (`reportWith_copy`). -/
def reportWith (attOf : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String)
    (tellLate : Stepping → Nat → Int64 → Handoff → Row → Stepping)
    (round : Stepping → Nat → Row → Round → Core.Time → Handoff → Notice → StepRecord → Stepping)
    (decides : State → Task → Bool)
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
  let (kept, code, words) := attOf s t row entry r current lateReview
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
  row := { row with
    completed := «at», failedTasks := r.failedTasks, reportKey := "",
    mainFailureRecorded := false, mainFailureNoRun := false, mainFailureEntry := 0, mainFailureAttempt := 0 }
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
    st := tellLate st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  st := { st with s.rows := st.s.rows.map fun earlier =>
    if earlier.task == t.id && earlier.place < t.«at» && earlier.mainFailureRecorded then { earlier with
      reportKey := "", mainFailureRecorded := false, mainFailureNoRun := false, mainFailureEntry := 0,
      mainFailureAttempt := 0 }
    else earlier }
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
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      let (merged, st') := recordMergedDefects st t row r
      st := if merged then goesOnFailed st' ti carried ended worked
        else returnWork st' ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := recordReport st t row entry r
    let (merged, st') := recordMergedDefects st t row r
    st := if merged then goesOnFailed st' ti carried ended worked
      else if onMain t && (namedFailed st'.s t row).length > 0 then returnWork st' ti 0 carried "" ended worked
      else if decides st'.s t then
        moveOn (tellRequestOnMain st' t row «at») ti carried ended worked
      else round st' ti row before «at» carried ended worked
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

theorem reportWith_settleStep_copy : reportWith.settleStep = report.settleStep := rfl

theorem reportWith_copy :
    reportWith attestationOf tellLateReview settleRound (fun x u => !githubDecides x u (attestedInputs x u u.«at»)) =
      report := by
  funext s at_ r
  unfold reportWith report
  rw [reportWith_settleStep_copy]

/-- `step` (`Step.lean:1024-1035`) over `rep` in place of `report`, the only caller of `attestationOf`, `tellLateReview`
and `settleRound`. -/
def stepRep (rep : State → Core.Time → Report → State × List Effect) (s : State) (e : Event) :
    State × List Effect :=
  if e.kind == EventReport then rep s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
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
silence after a rejection that returns nothing in place of the copy's, and with no review its report alone decides, as
at s2. -/
def stepWith : State → Event → State × List Effect :=
  stepRep (reportWith attestationOfS2 tellLateReviewS2 settleRoundS2 fun _ _ => false)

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
    commit := "c1", summary := "review", body := "{\"review\":1}", record := "rec-rev",
    version := 1, session := "s-rev" }

/-- The reviewer's report, the first fact's one event. -/
def reported : Event := NewReport 200 reviewerReport

/-- The first fact: the reviewer's report; then its close. -/
def acts1 : List Act := [.event reported]

/-- The state the first fact leaves with the plant. -/
def planted1 : State := factOf stepWith b1 acts1 210 [] []

/-- The first fact with the copy's step. -/
def copied1 : State := factOf step b1 acts1 210 [] []

/-- The plan's needs: `a` below `c`. -/
def rank (id : String) : Nat := if id == "c" then 1 else 0

/-! ## The run: the reviewer's report, then the read's answer -/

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

/-- At `b1` the reviewer's report is valid and current on an attesting plan, no late review, and GitHub does not decide
`c`'s review: `a`, the one input it attests, is on main (`githubDecidesOf` false; LEGION 2026-12-20 18:41Z), and the
report names no failure that goes on or returns (`ReviewOnMain`). The report alone decides it: the copy moves `c` on and
tells the reviewer once that the linked request decides nothing (`tellRequestOnMain`). -/
theorem b1_review_onMain :
    Workflow.Valid b1 reviewerReport ∧ b1.attests = true ∧ ¬ LateReviewed b1 reviewerReport ∧
    Workflow.ReviewOnMain b1 200 reviewerReport := by
  decide +kernel

/-- The state the planted report leaves is the configuration of the SHARED stall `StaleOwnEvidence`
(`ProgressClose.lean`): `c`, open, waiting at its gate, implements nothing and is not on main, `a` passed at a recorded
head, and `c`'s own evidence for `a` is a fail at `a`'s current passed head (`FailAtHead`); s2's rule is what writes
that fail. -/
theorem planted1_staleOwnEvidence : Close.StaleOwnEvidence planted1 := by decide +kernel

/-- The R9 clause of a review GitHub does not decide (`ReviewOnMain`, INFRA-3570 spec v135, "A review round") refutes
s2's linked rule: the clause's stepping before the settle holds either a late review's report_step effect or the tell
that the linked request decides nothing, a role message, and the settle keeps every effect of its stepping; the plant's
answer holds neither, ending the reviewer's run on the fail of `a` its round wrote. -/
theorem refutes : ¬ ValidReportAdvances stepWith := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    h37, -⟩ := h.at b1 200 reviewerReport
  obtain ⟨hv, -, -, hR⟩ := b1_review_onMain
  have hkinds : (stepWith b1 (NewReport 200 reviewerReport)).2.map (·.kind) =
      [EffectEndStep, EffectReadInputs, EffectReadInputs] := (planted1_waits (fun _ => True)).1
  -- every effect of a stepping the plant's answer settles is among the answer's kinds
  have key : ∀ (st : Stepping) (k : String), Settles st (stepWith b1 (NewReport 200 reviewerReport)) →
      st.effects.any (·.kind == k) = true → k ∈ [EffectEndStep, EffectReadInputs, EffectReadInputs] := by
    intro st k hS hany
    obtain ⟨f, hf, hfk⟩ := List.any_eq_true.1 hany
    obtain ⟨m, hm, -⟩ := MergedFailureFrames.kindsKept_settleAttestations st
    unfold Settles at hS
    have hout : f ∈ (stepWith b1 (NewReport 200 reviewerReport)).2 := by
      rw [hS]
      show f ∈ (settleAttestations st).effects
      rw [hm]
      exact List.mem_append_left _ hf
    have hin := List.mem_map_of_mem (f := (·.kind)) hout
    rw [hkinds] at hin
    have e : f.kind = k := beq_iff_eq.1 hfk
    rw [← e]
    exact hin
  rcases h37 hv hR with ⟨st, hS, -, -, -, -, -, l, recorded, hst, -, hrec⟩ | ⟨-, pre, hS, hpre⟩
  · have e1 : (recorded.map unId).any (·.kind == EffectReportStep) = recorded.any (·.kind == EffectReportStep) := by
      rw [List.any_map]; rfl
    have e2 : ((reportStep b1 200 reviewerReport).map unId).any (·.kind == EffectReportStep) =
        (reportStep b1 200 reviewerReport).any (·.kind == EffectReportStep) := by
      rw [List.any_map]; rfl
    have hr : recorded.any (·.kind == EffectReportStep) = true := by
      unfold Same at hrec
      rw [← e1, hrec, e2]
      decide +kernel
    have hk := key st EffectReportStep hS (by rw [hst]; simp only [List.any_append, hr, Bool.or_true])
    exact absurd hk (by decide)
  · have hm : pre.effects.any (·.kind == EffectRoleMessage) = true := by
      rw [hpre]
      decide +kernel
    exact absurd (key pre EffectRoleMessage hS hm) (by decide)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem run_refutes : ¬ ValidReportAdvancesRule stepWith := fun h =>
  refutes ((validReportAdvancesRule_iff _).1 h)

/-- The control: the copy's step meets the first fact's contract, and on the reviewer's report it writes no fail of
`a`, tells the reviewer once, on the linked pull request at the head its review decided at (`o/r#13` at `l1`), that the
request decides nothing, and ends the reviewer's run passed (the core's row8_b1). After the fact `c` waits at its next
step's gate on `a`'s pass, and is in no configuration of the SHARED stall `ReviewRoundOpen`: since INFRA-3570 spec v135
the report alone decides a review GitHub does not decide, so no round opens on the linked request. -/
theorem control_movesOn :
    FactActs step 210 [] [] b1 [] acts1 ∧
      (step b1 reported).2.any (·.kind == EffectRoleMessage) = true ∧
      (step b1 reported).2.any (fun e => e.kind == EffectEndStep && e.step.result == ResultPassed) = true ∧
      (step b1 reported).1.told.any (·.key == "L-7:3:c:1:1:o/r#13:l1") = true ∧
      copied1.evidence.map (fun a => (a.task, a.verdict)) = [("a", VerdictPass)] ∧
      (copied1.tasks.getD 1 default).wait = WaitAttestation ∧
      ¬ Close.ReviewRoundOpen copied1 (copied1.tasks.getD 1 default) :=
  ⟨acts1_copy, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel⟩

/--
info: 'Workflow.Faults.LinkedRejectionReport.b1_review_onMain' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms b1_review_onMain
/-- info: 'Workflow.Faults.LinkedRejectionReport.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LinkedRejectionReport.run_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_refutes
/--
info: 'Workflow.Faults.LinkedRejectionReport.planted1_staleOwnEvidence' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms planted1_staleOwnEvidence
/--
info: 'Workflow.Faults.LinkedRejectionReport.control_movesOn' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_movesOn

end Workflow.Faults.LinkedRejectionReport
