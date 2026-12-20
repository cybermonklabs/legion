import Cores.Workflow.Faults.HoldsToday

/-!
# Foreign rows on this branch

The copy itself takes reports current by phase and reads the implementer's row on pull request events. A foreign
role can therefore move a task on a row other than its own, breaking the loader's `stands` contract. The statement
excludes `ForeignRow`: its report clause until R2 merges (`infra-6532/report-place` e48a268e06da, LEGION's rule 9a)
and its pull request clause until pr-own-row merges (`infra-6532/pr-own-row-main` bdaa8f68883f, LEGION's 03:02Z own-row
decision); each fix is on its branch in copy and Go. Both are gaps with no Go backing: they exclude real Go behaviour on
base dd2687611432, where
Go's `report` takes such a report as current (`core/workflow/step.go:140`) and Go's `pullRequestEvent` reads the
implementer's row (`core/workflow/held.go:31`). This module shows the copy's own step reaching both clauses; the
local controls implement the two decisions.
-/

namespace Workflow.Faults.CurrentNoPlace

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.SettleAttest

/-- Report with the decided own-step currency, otherwise the copy's report. -/
def reportOwn (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
  let current := reported == stands && (stands != StepPhase || runsAt s StepPhase r.role) &&
    (stepAt t t.«at»).2 && (stepAt t t.«at»).1.role == r.role
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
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
    else if appliesImplementation pr then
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

/-- Pull request event with the decided own-step row and its run, otherwise the copy's event. -/
def pullOwn (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then return (st.s, [])
  let row := stepRow s t
  if row.commit == "" && row.record == "" then return (st.s, [])
  let pr := p.pullRequest
  let role := (stepAt t t.«at»).1.role
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» role).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» role).1).2
  else if row.commit == pr.head then
    if appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id t.«at» role
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

def reportControl (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportOwn s e.«at» e.report else step s e

def pullControl (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest then pullOwn s e.«at» e.pullRequest else step s e

def stepQ : LineStep := { (default : LineStep) with phase := Testing, role := "qa", claim := "cq" }
def stepT : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "ct" }
def stepM : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "cm" }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, attests := true,
    tasks := [{ (default : Task) with id := "a", line := [stepT, stepM], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "ct", entry := 1, given := true },
      { (default : Run) with
        task := "a", place := 7, role := "qa", claim := "q", entry := 1, given := true, phase := Testing }] }

def s1 : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, attests := true,
    tasks := [{ (default : Task) with id := "a", line := [stepQ, stepT, stepM], «at» := 2, state := TaskRunning }],
    runs := [{ (default : Run) with
      task := "a", place := 1, role := "qa", claim := "q", entry := 1, given := true, phase := Testing },
      { (default : Run) with task := "a", place := 2, role := Tester, claim := "ct", entry := 1, given := true }] }

def r0 : Report :=
  { (default : Report) with
    key := "k", claim := "q", role := "qa", task := "a", generation := 1, serving := 1, entry := 1,
    verdict := VerdictPass }
def e0 : Event := NewReport 5 r0

def stepCode : LineStep :=
  { (default : LineStep) with phase := Implementing, role := "coder", claim := "cc", implements := true }
def sp : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, attests := true,
    tasks := [{ (default : Task) with id := "a", line := [stepCode, stepM], «at» := 1, state := TaskRunning }],
    rows := [{ (default : Row) with task := "a", place := 0, role := Implementer, commit := "h1", completed := 3 }],
    runs := [{ (default : Run) with task := "a", place := 1, role := "coder", claim := "cc", entry := 1, given := true }] }
def ep : Event :=
  NewPullRequest 5
    { task := "a", own := true, tells := false,
      pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" } }

def eOwn : Event := NewReport 5 { r0 with role := Tester, claim := "ct", entry := 0, body := "{}" }

theorem s0_contract : HoldContract s0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel
theorem s1_contract : HoldContract s1 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel
theorem sp_contract : HoldContract sp := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The decidable `stands` part of the loader's contract. -/
def Stands (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAttestation → (stepAt t t.«at»).2 = true ∧ WorkStandsDoc s t
instance (s : State) : Decidable (Stands s) := by unfold Stands; infer_instance

/-- A fact that breaks `stands` refutes the guarantee with no event exclusion. -/
theorem refutes_of_stands {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : HoldContract s) (hk : e.kind ≠ EventAwaitAgent) (he : e.«at» ≠ 0) (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Stands (fact1 stepFn s e)) : ¬ FactKeepsBut (fun _ _ => False) NoObsoleteHoldExcept stepFn := by
  intro h
  have hk2 := (h s [.event e] e.«at» [] [] hs
    (by simp only [HoldActsOK]; exact ⟨trivial, EventGuard.of_kind hk, by simp, he, h1, trivial⟩)
    (by simp only [HoldCloseOK, HoldActsOK, Progress.runActs, List.foldl, Progress.applyAct]
        exact ⟨he, h2, trivial, h3, trivial⟩)).2
  exact hn (fun t ht hr hw => hk2.stands t ht hr hw)

/-- Both reports are foreign to the step on which the copy takes them current. -/
theorem reaches : ForeignRow s0 e0 := by decide +kernel
theorem reaches_placed : ForeignRow s1 e0 := by decide +kernel

/-- The copy moves on the foreign report and leaves work that does not stand. -/
theorem fires : ((fact1 step s0 e0).tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Stands (fact1 step s0 e0) := by decide +kernel
theorem fires_placed : ((fact1 step s1 e0).tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Stands (fact1 step s1 e0) := by decide +kernel

theorem refutes : ¬ FactKeepsBut (fun _ _ => False) NoObsoleteHoldExcept step :=
  refutes_of_stands s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2
theorem refutes_placed : ¬ FactKeepsBut (fun _ _ => False) NoObsoleteHoldExcept step :=
  refutes_of_stands s1_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    fires_placed.2

/-- The foreign implementer's row is the row of no step, not the coder's step. -/
theorem reaches_pull : ForeignRow sp ep := by decide +kernel
theorem fires_pull : ((fact1 step sp ep).tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Stands (fact1 step sp ep) := by decide +kernel
theorem refutes_pull : ¬ FactKeepsBut (fun _ _ => False) NoObsoleteHoldExcept step :=
  refutes_of_stands sp_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    fires_pull.2

/-- The decided report rule leaves each task at its own step and keeps the contract's standing condition. -/
theorem control : ((fact1 reportControl s0 e0).tasks.getD 0 default).«at» = 1 ∧
    ((fact1 reportControl s0 e0).tasks.getD 0 default).wait = "" ∧
    NoObsoleteHold (fact1 reportControl s0 e0) ∧ Stands (fact1 reportControl s0 e0) := by decide +kernel
theorem control_placed : ((fact1 reportControl s1 e0).tasks.getD 0 default).«at» = 2 ∧
    ((fact1 reportControl s1 e0).tasks.getD 0 default).wait = "" ∧
    NoObsoleteHold (fact1 reportControl s1 e0) ∧ Stands (fact1 reportControl s1 e0) := by decide +kernel
/-- The decided pull-request row leaves the coder's task at its own step. -/
theorem control_pull : ((fact1 pullControl sp ep).tasks.getD 0 default).«at» = 1 ∧
    ((fact1 pullControl sp ep).tasks.getD 0 default).wait = "" ∧
    NoObsoleteHold (fact1 pullControl sp ep) ∧ Stands (fact1 pullControl sp ep) := by decide +kernel
/-- The copy also preserves the condition for a report of the task's own role. -/
theorem control_own : ¬ ForeignRow s0 eOwn ∧
    ((fact1 step s0 eOwn).tasks.getD 0 default).wait = WaitAttestation ∧
    NoObsoleteHold (fact1 step s0 eOwn) ∧ Stands (fact1 step s0 eOwn) := by decide +kernel

/-- info: 'Workflow.Faults.CurrentNoPlace.sp_contract' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sp_contract
/-- info: 'Workflow.Faults.CurrentNoPlace.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.CurrentNoPlace.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CurrentNoPlace.control_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_placed
/-- info: 'Workflow.Faults.CurrentNoPlace.refutes_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_placed
/-- info: 'Workflow.Faults.CurrentNoPlace.reaches' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reaches
/-- info: 'Workflow.Faults.CurrentNoPlace.reaches_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reaches_placed
/-- info: 'Workflow.Faults.CurrentNoPlace.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.CurrentNoPlace.fires_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_placed
/-- info: 'Workflow.Faults.CurrentNoPlace.reaches_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reaches_pull
/-- info: 'Workflow.Faults.CurrentNoPlace.fires_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_pull
/-- info: 'Workflow.Faults.CurrentNoPlace.refutes_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_pull
/-- info: 'Workflow.Faults.CurrentNoPlace.control_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_pull
/-- info: 'Workflow.Faults.CurrentNoPlace.control_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_own

end Workflow.Faults.CurrentNoPlace
