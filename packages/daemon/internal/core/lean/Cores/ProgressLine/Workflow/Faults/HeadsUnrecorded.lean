import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.Faults.LateReportJoinWait

namespace ProgressLine
open _root_.Workflow

/-!
# HeadsUnrecorded: a step passes at no head, and the copy records "" as the task's passed head

LEGION's decision of 2026-12-18 08:34Z, item (8) (#10082), on the progress guarantee's exclusion `HeadsRecorded`: an
`EventOK` contract citing `api/handoff.go:351` (the completion route refuses a blank commit) stands only if no role
today completes without a commit; if one does, the rule now. At daemon-cutover 3e5132c7 one does
(`local/review-handler-for-go.md`, item 8): `api/handoff.go:351` holds the implementer, the merger and a role of the
deployment or the plan to a commit, `api/attestation.go:43-66` a step that attests an input, and nothing holds the
planner, or a tester or reviewer at a step that attests nothing, to one. A task that implements nothing records its
passed head at its last step (`core/workflow/attest.go:710-723`, `passAttested`): the row's commit, else the approved
head at a review, else the task's own pull request's head, and Legion opens that pull request only where the task's
branch holds a commit its base lacks (`daemon/outbox_task_branch.go:219-223`). So the planner's completion of such a
task's last step, with no own pull request, records "" (`HeadsRecorded` false).

The rule (rule 16b of `Proofs.lean`'s statement, `passesHeadless`): a current completion whose taking passes its task's
step where that pass records a head, and that names none, is refused `HANDOFF_HEAD_REQUIRED`, unspent.

`report` here is the copy's `report` at `origin/infra-6532/settle-fixpoint` e35f4e35, before the rule. `HeadRule` is
rule 16b as a property of a report function; the copy keeps it (`rule`, from `clause6`) and today's `report` does not
(`refutes`), on `before ""`: task `p` implements nothing, needs the done `u`, and runs its one step, the planner's,
with no pull request of its own; the planner completes it naming no commit. `controls`: the copy refuses that
completion and changes nothing but its allocator, today's `report` takes it and leaves `p` passed at the head "", and
the copy takes the same completion naming a commit, or with `p`'s own pull request open, and records that head.
-/

namespace Workflow.Faults.HeadsUnrecorded

open Workflow

/-- The copy's `report` at e35f4e35, before rule 16b. -/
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

/-- Rule 16b as a property of a report function `rep`: a report that passes rule 9a and rules 10 to 16, and whose
taking passes its task's step where that pass records a head, naming none (`HeadMissing`), is refused
`HANDOFF_HEAD_REQUIRED`, unspent. Rule 9a tests exactly `JoinWaiting`: a current report of a task waiting for its join
is refused `HANDOFF_JOIN_WAITING` first (`Step.lean:720-725` at da1894cd; `JoinWaitingRules.join_waiting_refused`).
That refusal leaves the key unspent and changes nothing but the effect allocator (`join_waiting_refused_case`). -/
def HeadRule (rep : State → Core.Time → Report → State × List Effect) : Prop :=
  ∀ s t r, Judged s r → (Current s r ∨ Left s r) → ¬ JoinWaiting s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r →
    ¬ RatingMismatch s r → HeadMissing s r → Refused s 400 "HANDOFF_HEAD_REQUIRED" (rep s t r)

/-- The copy keeps rule 16b for reports rule 9a passes: clause 6 of the statement (`clause6`). -/
theorem rule : HeadRule Workflow.report := by
  intro s t r hJ hcl hjw hl hRet hF hAt hB hRat hH
  have hI : Invalid s r :=
    Or.inr (Or.inr ⟨hJ, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hH)))))))⟩)
  exact (clause6 (t := t) hI).2.2.2.2.2.2.2.2.2.2.2.1 hJ hcl hjw hl hRet hF hAt hB hRat hH

/-- The excluded case is refused 409 `HANDOFF_JOIN_WAITING`, with the key unspent and the state unchanged except for
the effect allocator (`JoinWaitingRules.join_waiting_refused`). -/
theorem join_waiting_refused_case {s : State} {t : Core.Time} {r : Report}
    (hJ : Judged s r) (hW : JoinWaiting s r) :
    Refused s 409 "HANDOFF_JOIN_WAITING" (Workflow.report s t r) ∧
      (Workflow.report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧
      (Workflow.report s t r).2 = [JoinWaitingRules.joinWaitingEffect s r] ∧
      (appliedOf (Workflow.report s t r).1.applied r.key).2 = (appliedOf s.applied r.key).2 :=
  JoinWaitingRules.join_waiting_refused ⟨hJ, hW⟩

/-- The old `HeadRule` without the rule-9a exclusion is false of the copy. The kernel-checked witness is
`LateReportJoinWait.head_required_cx`, whose `HeadRequiredBefore9a` is the old statement. -/
theorem old_rule_refuted : ¬ LateReportJoinWait.HeadRequiredBefore9a Workflow.report :=
  LateReportJoinWait.head_required_cx.2.2.2

/-! ## The planner's completion of a task that implements nothing -/

def cPlanner : String := "LEG-8/planner"

/-- `u` implements and is done at `u1`. -/
def doneInput : Task :=
  { (default : Task) with
    id := "u",
    line := [{ (default : LineStep) with
               phase := Implementing, role := Implementer, claim := "LEG-8/impl", implements := true }],
    «at» := 1, state := TaskDone, passedHead := "u1", joinedHead := "u1",
    joinedInputs := [{ key := "head:u", head := "u1" }] }

/-- `p` implements nothing: it needs `u`, joined at `u1`, and its one step is the planner's. `pull` is the state of
its own pull request, "" for none, at `p1`. -/
def planTask (pull : String) : Task :=
  { (default : Task) with
    id := "p", line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := cPlanner }],
    «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "u1",
    joinedInputs := [{ key := "u", head := "u1" }], joinAttempt := 1, pullState := pull,
    pullHead := if pull == "" then "" else "p1" }

/-- The plan attests; the planner's run of `p`'s step is entry 1. -/
def before (pull : String) : State :=
  { (default : State) with
    issue := "LEG-8", tree := "LEG-8", generation := 2, owner := "LEG-8/architect", attests := true,
    tasks := [doneInput, planTask pull],
    runs := [{ (default : Run) with
               task := "p", place := 1, role := Planner, claim := cPlanner, entry := 1, given := true }] }

/-- The planner completes `p`'s step with its plan report, naming `commit`. -/
def planReport (commit : String) : Report :=
  { (default : Report) with
    key := "p-plan:" ++ commit, claim := cPlanner, role := Planner, task := "p", generation := 2, serving := 2,
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}", write := WriteWritten,
    record := "rec-p", version := 1, session := "s-planner" }

/-! ## The facts, the controls and the refutation -/

/-- On `before ""` the planner's completion naming no commit passes rules 10 to 16 and is rule 16b's case. -/
theorem facts :
    Judged (before "") (planReport "") ∧ Current (before "") (planReport "") ∧ (before "").lingers = false ∧
    ¬ ReturnRefused (before "") (planReport "") ∧ ¬ ForwardFenced (before "") (planReport "") ∧
    ¬ AttestationRefused (before "") (planReport "") ∧ ¬ BodyMismatch (before "") (planReport "") ∧
    ¬ RatingMismatch (before "") (planReport "") ∧ HeadMissing (before "") (planReport "") := by
  decide +kernel

/-- The controls: the copy refuses the headless completion, its state changed only in its allocator; today's `report`
takes it and leaves `p` passed at the head ""; the copy takes the same completion naming `p2`, or with `p`'s own pull
request open at `p1`, and records that head as `p`'s passed head. -/
theorem controls :
    ((step (before "") (NewReport 200 (planReport ""))).2.map (·.refuse.code)) = ["HANDOFF_HEAD_REQUIRED"] ∧
    (step (before "") (NewReport 200 (planReport ""))).1 = { before "" with lastEffect := (before "").lastEffect + 1 } ∧
    ((report (before "") 200 (planReport "")).1.tasks.getD 1 default).state = TaskPassed ∧
    ((report (before "") 200 (planReport "")).1.tasks.getD 1 default).passedHead = "" ∧
    ((step (before "") (NewReport 200 (planReport "p2"))).1.tasks.getD 1 default).state = TaskPassed ∧
    ((step (before "") (NewReport 200 (planReport "p2"))).1.tasks.getD 1 default).passedHead = "p2" ∧
    ((step (before PullRequestOpen) (NewReport 200 (planReport ""))).1.tasks.getD 1 default).state = TaskPassed ∧
    ((step (before PullRequestOpen) (NewReport 200 (planReport ""))).1.tasks.getD 1 default).passedHead = "p1" := by
  decide +kernel

/-- Today's `report` takes the completion rule 16b refuses. -/
theorem refutes : ¬ HeadRule report := by
  intro h
  obtain ⟨hJ, hc, hl, hRet, hF, hAt, hB, hRat, hH⟩ := facts
  have hR := (h (before "") 200 (planReport "") hJ (Or.inl hc) (by decide +kernel)
    hl hRet hF hAt hB hRat hH).1
  have hP : ((report (before "") 200 (planReport "")).1.tasks.getD 1 default).state = TaskPassed := controls.2.2.1
  rw [hR] at hP
  exact absurd hP (by decide +kernel)

/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.join_waiting_refused_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_waiting_refused_case
/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.old_rule_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_rule_refuted
/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'ProgressLine.Workflow.Faults.HeadsUnrecorded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HeadsUnrecorded

end ProgressLine
