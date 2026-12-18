import Cores.Workflow.Faults.HoldsToday

/-!
# CurrentNoPlace: a report of a role that is not its task's current step's role moves the task

LEGION's decision of 2026-12-18 03:24Z (INFRA-6532 p-core-holds, model first; refining 03:02Z): a report is current
only where its role is the role of the step its task stands at, so the row it writes is the task's own step row; any
other report takes the not-current path (its row recorded, its step reported, no task moved). Before it, a report current
by its phase alone could move its task on from a step whose row it did not write: at the step before the merge it took
the task to the merge's shut gate, where the task waited for its attestation with no completed row at its own step,
which no settle ever reads as standing.

`reportToday placed` is the copy's `report` with the currency before the decision: with `placed` false, by its phase
alone (as it was before 03:02Z); with `placed` true, also where the role has some place on the task (the rule of 03:02Z,
which 03:24Z refines). Each plant answers a report with it and every other event as the copy does, and each breaks the
loader's contract the guarantee keeps (`stands`), so each refutes the guarantee:

- `plantNoPlace` on `s0` (the proof lane's counterexample (C)): task `a` at its tester step, the last before the merge;
  a run of the role `qa`, which has no place on `a`, of phase testing;
- `plantPlaced` on `s1` (counterexample (C2)): `a`'s line is a `qa` step, a tester step and the merge, `a` stands at the
  tester's; `qa`'s report is current under 03:02Z, writes its row at place 1, and moves `a` from place 2.

The copy takes each report on the not-current path, moves nothing, leaves no obsolete hold and keeps `stands`
(`control`, `control_placed`).
-/

namespace Workflow.Faults.CurrentNoPlace

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.SettleAttest

/-- The copy's `report` with the currency before LEGION's decision of 2026-12-18 03:24Z. -/
def reportToday (placed : Bool) (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
  let current := (!placed || place != 0) && reported == stands &&
    (stands != StepPhase || runsAt s.tasks StepPhase r.role)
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

/-- The currency by phase alone on every report; the copy's step on every other event. -/
def plantNoPlace (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportToday false s e.«at» e.report else step s e

/-- The currency of 03:02Z (the role has some place) on every report; the copy's step on every other event. -/
def plantPlaced (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportToday true s e.«at» e.report else step s e

def stepQ : LineStep :=
  { (default : LineStep) with phase := Testing, role := "qa", claim := "cq" }
def stepT : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "ct" }
def stepM : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "cm" }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, attests := true,
    tasks := [{ (default : Task) with id := "a", line := [stepT, stepM], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with
      task := "a", place := 7, role := "qa", claim := "q", entry := 1, given := true, phase := Testing }] }

def s1 : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, attests := true,
    tasks := [{ (default : Task) with id := "a", line := [stepQ, stepT, stepM], «at» := 2, state := TaskRunning }],
    runs := [{ (default : Run) with
      task := "a", place := 1, role := "qa", claim := "q", entry := 1, given := true, phase := Testing }] }

def r0 : Report :=
  { (default : Report) with
    key := "k", claim := "q", role := "qa", task := "a", generation := 1, serving := 1, entry := 1,
    verdict := VerdictPass }

def e0 : Event := NewReport 5 r0

theorem s0_contract : HoldContract s0 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem s1_contract : HoldContract s1 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

instance (s : State) (t : Task) : Decidable (WorkStandsDoc s t) := by unfold WorkStandsDoc; infer_instance

/-- The `stands` part of the loader's contract, decidable. -/
def Stands (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAttestation → (stepAt t t.«at»).2 = true ∧ WorkStandsDoc s t

instance (s : State) : Decidable (Stands s) := by unfold Stands; infer_instance

/-- A plant whose fact of `e`, from a contract-meeting state, breaks `stands` refutes the guarantee. -/
theorem refutes_of_stands {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hs : HoldContract s) (hk : e.kind ≠ EventAwaitAgent) (he : e.«at» ≠ 0) (h1 : Progress.IdsPositive (stepFn s e).2)
    (h2 : Progress.IdsPositive (stepFn (stepFn s e).1 (NewSettle e.«at»)).2)
    (h3 : Progress.IdsPositive (stepFn (stepFn (stepFn s e).1 (NewSettle e.«at»)).1
      (NewAgentAvailable e.«at» (stepFn (stepFn s e).1 (NewSettle e.«at»)).1.generation)).2)
    (hn : ¬ Stands (fact1 stepFn s e)) : ¬ FactKeepsNoObsoleteHoldExcept stepFn := by
  intro h
  have hk2 := (h s [.event e] e.«at» [] hs
    (by simp only [HoldActsOK]; exact ⟨trivial, EventGuard.of_kind hk, he, h1, trivial⟩)
    (by simp only [HoldCloseOK, HoldActsOK, Progress.runActs, List.foldl, Progress.applyAct]
        exact ⟨he, h2, trivial, h3⟩)).2
  exact hn (fun t ht hr hw => hk2.stands t ht hr hw)

/-- The control on `s0`: the copy takes `qa`'s report on the not-current path; `a` stays at its tester step, nothing is
held obsolete, and the fact keeps `stands`. -/
theorem control : ((fact1 step s0 e0).tasks.getD 0 default).«at» = 1 ∧ NoObsoleteHold (fact1 step s0 e0) ∧
    Stands (fact1 step s0 e0) := by
  decide +kernel

/-- The plant takes `a` to the merge's shut gate, where it waits for its attestation at a step whose work does not
stand. -/
theorem fires : ((fact1 plantNoPlace s0 e0).tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Stands (fact1 plantNoPlace s0 e0) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plantNoPlace :=
  refutes_of_stands s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    fires.2

/-- The control on `s1`: the copy takes `qa`'s report, of a role with a place on `a` but not at the step `a` stands
at, on the not-current path; `a` stays at the tester's step, nothing is held obsolete, and the fact keeps `stands`. -/
theorem control_placed : ((fact1 step s1 e0).tasks.getD 0 default).«at» = 2 ∧ NoObsoleteHold (fact1 step s1 e0) ∧
    Stands (fact1 step s1 e0) := by
  decide +kernel

/-- The plant of 03:02Z takes `a` from the tester's step to the merge's shut gate on `qa`'s row of place 1. -/
theorem fires_placed : ((fact1 plantPlaced s1 e0).tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Stands (fact1 plantPlaced s1 e0) := by
  decide +kernel

theorem refutes_placed : ¬ FactKeepsNoObsoleteHoldExcept plantPlaced :=
  refutes_of_stands s1_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    fires_placed.2

/-- info: 'Workflow.Faults.CurrentNoPlace.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.CurrentNoPlace.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CurrentNoPlace.control_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_placed
/-- info: 'Workflow.Faults.CurrentNoPlace.refutes_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_placed

end Workflow.Faults.CurrentNoPlace
