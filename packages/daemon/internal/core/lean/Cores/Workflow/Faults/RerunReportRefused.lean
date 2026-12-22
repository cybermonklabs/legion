import Cores.Workflow.ReportRuleSettle
import Cores.Workflow.Witnesses.Round

/-!
# RerunReportRefused: the report of a stale step that runs again at its task's merge is refused

`report` here is the copy's `report` with one change: its `current` lacks the `|| rerun` disjunct (S3, LEGION
2026-12-17 23:31Z, point 2: "the report of a stale step that runs again in place while its task stands at its merge is
taken at its own place"), so such a report is judged at the phase its task stands at, the merge. The placement guard and the review round's open and close effects still follow the copy. `stepWith` is the copy's `step`
with this `report` at every event of kind `Report`.

The state `here`: task `a` at its merge (3) on the line implement (1), test (2), merge (3), its test step owed again
(`reruns = [2]`), its approval reading no since a reset; the tester's run of entry 1 at place 2 is given, its row holds
the pass that run made at 150. The event `ev`: that tester reports a pass again at `h2`, at a new key.

- `fires`: the plant refuses it `HANDOFF_NOT_CURRENT_PHASE`, the key spent: the report is not current, and its run
  does not run unreported (doc.go rule 10), so no rule takes it; task `a` still owes its rerun of place 2.
- `refutes`: `ValidReportAdvancesRuleSettle` (INFRA-6532 R9, its R5 case `RerunOutcomeWith`) refuses this step: the
  report is valid and of a rerun (`ReportRule.Rerun`), so its run ends passed after rule 17's taken step
  (`RerunPassesFrom`), and the plant's answer is its refusal alone.
- `control`: the copy meets it (`valid_report_advances_rule_settle`); `control_here` reads it on the same state and
  event: the copy takes the pass at place 2 (`rerunPassed`): place 2 leaves the reruns, the run ends passed, task `a`
  stays at its merge and, no stale step left, its merger is told to hold while the approval reads no (A8).
- `fires_rerunning`: where the run does run unreported (the rerun's entry 2 cleared its row, `enteredRow`), rule 10
  takes the plant's report as one that left its phase: it moves nothing and emits nothing, and task `a` still owes its
  rerun, where the copy passes it.
-/

namespace Workflow.Faults.RerunReportRefused

open Workflow.Rows.Fixtures (task run issue reportOf implementer tester)
open Workflow.Witnesses.Round (merger pull)

/-- The copy's `report`, its `current` without `|| rerun`. -/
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
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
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
  -- A selected merge rerun reports at its own place. An ordinary report of the standing phase
  -- still has to name the active place and its own run.
  let rerun := stands == Merging && t.state == TaskRunning && place != t.«at» && t.reruns.head? == some place && ran &&
    entry.given
  if !rerun && reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  let lateReview := current && lateReviewReport s t row entry r
  let decides := reviews && current && !lateReview
  if let some (status, code, words) := reviewAdmission reviews ran decides
      (!rerun || rerunEntryRaised s t place entry) row entry r then
    return refuse st status code words
  if r.returnTo > 0 then
    let words := returnRefusal s.issue t (reportReturnSite t place rerun reviews current r) reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  if let some (code, words) := reviewBasisRefusal decides t rerun s.pullRequest entry r then
    return refuse st 409 code words
  if decides then
    row := { row with decision := reviewDecision row.decision entry r }
  let (kept, code, words) := attestationOfAt s t row entry r (if rerun then place else t.«at») current lateReview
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
  if decides then
    row := reviewedHead s row entry r
    st := { st with s.linked := recordLinkedCompletion st.s t entry row.decision }
    let pr := st.s.pullRequest
    if pr.state != "" && pr.task == t.id && pr.head == r.commit then
      if r.verdict == VerdictPass then
        st := { st with s.pullRequest.approval := { yes := true, head := r.commit } }
      else
        st := { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := "the reviewer requested changes" }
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
  let mut answeredRound := 0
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
        if rerun then st := clearReruns st ti
        st := returnWork st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    let (episode, withoutRound) := clearRound st ti
    answeredRound := episode
    st := settleRound withoutRound ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  st := settleAttestations st
  if answeredRound != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := "round", subject := roundSubject s.issue t.id, episode := answeredRound,
                 outcome := Core.Answered } }).2
  return (st.s, st.effects)
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

/-- The copy's `step` with the planted `report` at every event of kind `Report`. -/
def stepWith (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report else Workflow.step s e

/-- Implement (1), test (2), merge (3). -/
def testLine : List LineStep := [implementer, tester, merger]

/-- The tester's row at place 2: the pass its run of entry 1 made at 150, at `h1`. -/
def testRow : Row :=
  { (default : Row) with task := "a", place := 2, role := Tester, claim := "LEG-7/" ++ Tester, commit := "h1",
                         verdict := VerdictPass, completed := 150 }

/-- Task `a` at its merge, its test step owed again (`reruns = [2]`), the tester's run of entry 1 given and its row
completed; its own pull request open at `h2` on `main`, the approval reading no since a reset. -/
def here : State :=
  { issue [{ task "a" testLine 3 with reruns := [2] }] [run "a" 1 Implementer 1, run "a" 2 Tester 1] with
    rows := [testRow]
    pullRequest := { pull "h2" MergeStateClean with
      base := "main", resetWhy := "a new commit that is no merge of main" } }

/-- The tester's pass of its run of entry 1 at `h2`, at a new key. -/
def tested : Report := { reportOf "k2" Tester "a" 1 VerdictPass "passes again at h2" with body := "tested at h2" }

def ev : Event := NewReport 200 tested

/-- The same task while its rerun runs: the rerun's entry raised the run's entry to 2 and cleared its row
(`enteredRow`). -/
def rerunning : State :=
  { here with
    runs := [run "a" 1 Implementer 1, run "a" 2 Tester 2]
    rows := [{ (default : Row) with task := "a", place := 2, role := Tester, claim := "LEG-7/" ++ Tester }] }

/-- The tester's pass of the rerun's entry 2. -/
def rerunEv : Event := NewReport 200 { tested with entry := 2 }

/-- The plant refuses the tester's pass, its key spent, and task `a` still owes its rerun of place 2. -/
theorem fires :
    (stepWith here ev).2.map (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "HANDOFF_NOT_CURRENT_PHASE")] ∧
    (stepWith here ev).1.applied.map (·.key) = ["k2"] ∧
    ((stepWith here ev).1.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `ValidReportAdvancesRuleSettle` refuses the plant: the tester's pass is a valid report of a rerun, so its
run ends passed after rule 17's taken step (`RerunPassesFrom`, R5), and the first effect of the plant's answer is its
refusal. -/
theorem refutes : ¬ ValidReportAdvancesRuleSettle stepWith := fun h => by
  have hrule : ValidReportAdvancesRuleWithOn SettlesRule (stepWith here ev) here 200 tested := h here ev rfl
  unfold ValidReportAdvancesRuleWithOn at hrule
  dsimp only at hrule
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, -, hrerun⟩ := hrule
  obtain ⟨pre, ⟨A, hout, hA⟩, hpass, -⟩ :=
    hrerun (ReportRule.valid_iff.mpr (by decide +kernel)) (by decide +kernel) (by decide +kernel)
  obtain ⟨hhead, -⟩ := hpass (Or.inl (by decide +kernel)) rfl
  obtain ⟨htasks', l, hsame⟩ := hhead (by decide +kernel)
  have htasks := htasks'.resolve_right (fun h => absurd h.1 (by decide +kernel))
  obtain ⟨-, -, -, -, m, hm, -⟩ := hA (by rw [htasks]; decide +kernel)
  unfold Workflow.Same at hsame
  have hB : (rerunTaken here 200 tested).effects = [] := by decide +kernel
  have ho : (stepWith here ev).2 = pre.effects ++ m := by rw [hout]; exact hm
  have key : ((stepWith here ev).2.map unId).head? =
      some (unId (endStepOf { worked here 200 tested with result := ResultPassed })) := by
    rw [ho, List.map_append, hsame, hB]
    rfl
  have hk : ((stepWith here ev).2.map unId).head?.map (·.kind) = some EffectRefuse := by decide +kernel
  rw [key] at hk
  exact absurd hk (by decide +kernel)

theorem control : ValidReportAdvancesRuleSettle Workflow.step := valid_report_advances_rule_settle

/-- The control on the same state and event: the copy takes the pass at place 2: no rerun is owed, task `a` stays at
its merge, the run ends passed, and the merger is told to hold at `h2` (the approval reads no). -/
theorem control_here :
    ((Workflow.step here ev).1.tasks.getD 0 default).reruns = [] ∧
    standing ((Workflow.step here ev).1.tasks.getD 0 default) = Merging ∧
    (Workflow.step here ev).2.map (fun f => (f.kind, f.step.place, f.step.result, f.message.to)) =
      [(EffectEndStep, 2, ResultPassed, ""), (EffectRoleMessage, 0, "", "LEG-7/merger")] ∧
    (Workflow.step here ev).1.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-- While the rerun runs, the plant takes the pass as a report that left its phase: no effect, the rerun still owed;
the copy passes it. -/
theorem fires_rerunning :
    (stepWith rerunning rerunEv).2 = [] ∧ ((stepWith rerunning rerunEv).1.tasks.getD 0 default).reruns = [2] ∧
    ((Workflow.step rerunning rerunEv).1.tasks.getD 0 default).reruns = [] ∧
    (Workflow.step rerunning rerunEv).2.map (·.kind) = [EffectEndStep, EffectRoleMessage] := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunReportRefused.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunReportRefused.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunReportRefused.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.RerunReportRefused.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here
/--
info: 'Workflow.Faults.RerunReportRefused.fires_rerunning' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fires_rerunning

end Workflow.Faults.RerunReportRefused
