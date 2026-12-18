import Cores.Workflow.StepOwnWorker
import Cores.Workflow.Witnesses.StepOwnWorker

/-!
# ForeignRolePasses: another task's worker passes a task's step

`report` here is the copy's before LEGION's rule of 2026-12-18 18:52Z (`23d2b9bc`; #10082's Go at `1f57adef`,
`core/workflow/step.go:115-130`): it takes a completion as current where its reported phase, the phase of the reported
run's own task, is the task's standing, whatever its role, and where the role has no place on the task's line its
rule 7 reads the worker from that role's run of any task (`roleEntryRun`). ProgressProof's route `cx_foreignRoleReport`
found the shape.

`fires` is the plant on `Witnesses.StepOwnWorker.twoSteps`: `u`'s `y` worker completes naming `t`, which stands at its
step of role `x`. Rule 7 passes on `u`'s worker, the completion writes `u`'s row, and `t` passes its `x` step: its pass
reads `t`'s own `x` row, which holds no commit, so `t`'s `passedHead` is "", and the key is spent with no refusal. The
copy refuses it (`Witnesses.StepOwnWorker.foreign_role_refused`). `refutes` is the plant against
`StepOwnWorker.OwnWorkerOnly`. `control`: on `t`'s own `x` worker's pass the plant is the copy: `t` passes at `hx`.
-/

namespace Workflow.Faults.ForeignRolePasses

open Workflow Workflow.StepOwnWorker Workflow.Witnesses.StepOwnWorker

/-- The copy's `report` before the rule: no refusal of a moving completion of another role's step. -/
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

def plantOut : State × List Effect := report twoSteps 100 yPass

/-- The plant passes `t`'s `x` step on `u`'s `y` worker's completion: `t` passed with `passedHead` "", the key spent,
the one row written `u`'s (its claim and commit), and no refusal. The copy refuses it with nothing else changed. -/
theorem fires :
    (plantOut.1.tasks.getD 0 default).state = TaskPassed ∧ (plantOut.1.tasks.getD 0 default).passedHead = "" ∧
    plantOut.1.applied.map (·.key) = ["y-pass"] ∧
    plantOut.1.rows.map (fun w => (w.task, w.place, w.role, w.claim, w.commit)) = [("u", 1, "y", "LEG-1/y", "hy")] ∧
    plantOut.2.all (·.kind != EffectRefuse) = true ∧
    Workflow.report twoSteps 100 yPass = ({ twoSteps with lastEffect := 1 }, (Workflow.report twoSteps 100 yPass).2) ∧
    (Workflow.report twoSteps 100 yPass).2.map (·.kind) = [EffectRefuse] := by
  decide +kernel

/-- The control: on `t`'s own `x` worker's pass the plant is the copy, and `t` passes at `hx`. -/
theorem control :
    report twoSteps 100 xPass = Workflow.report twoSteps 100 xPass ∧
    ((report twoSteps 100 xPass).1.tasks.getD 0 default).state = TaskPassed ∧
    ((report twoSteps 100 xPass).1.tasks.getD 0 default).passedHead = "hx" := by
  decide +kernel

/-- `OwnWorkerOnly` refuses the plant: `yPass` on `twoSteps` is past rules 1 to 6, moving, and of a role that works no
step `t` stands at, and the plant passes `t` where the rule asks the refusal, which leaves `t` running. -/
theorem refutes : ¬ OwnWorkerOnly report := by
  intro h
  have hT : OfTask twoSteps yPass := by decide
  have hm : moving twoSteps (Case.task twoSteps yPass) yPass (Case.stands twoSteps yPass) = true := by decide
  have hn : NotTheStepsOwn twoSteps (Case.task twoSteps yPass) yPass := Or.inl (by decide)
  obtain ⟨w, hw⟩ := h twoSteps 100 yPass hT hm hn
  have hs := congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).state) hw
  have hp : ((report twoSteps 100 yPass).1.tasks.getD 0 default).state = TaskPassed := fires.1
  have hr : ((refuse { s := twoSteps, effects := [], «at» := 100 } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w).1.tasks.getD 0
      default).state = TaskRunning := rfl
  rw [hp, hr] at hs
  exact absurd hs (by decide)

/-- info: 'Workflow.Faults.ForeignRolePasses.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ForeignRolePasses.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ForeignRolePasses.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ForeignRolePasses
