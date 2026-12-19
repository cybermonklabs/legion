import Cores.Workflow.Witnesses.NarrowedMainGate

/-!
# Two fixes of the gate of a task on main, compared on the same routes (INFRA-6532)

`Witnesses/NarrowedMainGate.lean` showed that narrowing the gate of a task on main (LEGION 2026-12-18 15:49Z) to Go's
entry into verifying still reaches guard (a)'s stalls. The reason is the order inside a pass: the gate is read before
the same pass rejoins a passed attester whose evidence is stale. This module runs two fixes on the routes of that
module and of `Faults/MainGateStalls.lean`.

* (A) `stepA`: the narrowed gate, and each passed attester whose join or evidence is stale rejoined before the pass
  reads any gate (`rejoinStalePassed`, as `rerunDone` orders the done attesters, `Step.lean:568-574`). The copy's step
  over the copy's gate and pass in this form is the copy's on the route (`stepP_faithful`).
* (B) `stepB`: no exception for a task on main; the gate is Go's core gate today (`goGate`,
  `core/workflow/attest.go:796-812` at #10082's head b67fe176): every other task finished (`inputDone`, `inputDone_iff`:
  done, verifying, or passed with its work on main; a passed task off main holds the gate), then a task on main passes.

On the route with the stale tester after the merge task, and with a done tester beside it, neither fix lets `m` verify
before the tester runs again, and no such configuration holds at the end (`a_tester_after_no_stall`,
`a_done_tester_no_stall`, `b_tester_after_no_stall`, `b_done_tester_no_stall`). The aede configuration of
`MainGateWaits` is rejoined under both (`stuck_rejoins`, through the waiting rejoin on main, `Step.lean:525-527`; Go's
`attest.go:1043` at b67fe176). A task on main waiting at either gate waits through M6 for a task that can move
(`wait_progresses`). (B) admits a passed attester on main whose evidence is stale, and the same pass rejoins it after
the gate; such an attester cannot report a failure (`ownOnMainFailure`, `Attest.lean:482-483, 516-517`), so nothing
runs again and no stall follows (`b_on_main_attester_cannot_fail`). Under (A) the same fact rejoins it first.
-/

namespace Workflow.Witnesses.GateFixes

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Faults.ProgressMergedGateWaits (moveOnGate settleRoundGate settlePassGate pullRequestEventGate stepGate)
open Workflow.Witnesses.NarrowedMainGate (narrowGate)

/-! ## (B): Go's core gate today -/

/-- Go's `mergeAttested` (`core/workflow/attest.go:796-812` at #10082's head b67fe176): the finish first; the read of
the task's own head asked only for a task off main; every other task finished (`inputDone`: done, verifying, or passed
with its work on main); then a task on main passes, and any other on its own coverage. -/
def goGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  if !onMain t then
    st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  if onMain t then
    return (true, st)
  return ((passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t), st)

/-- The copy's step with Go's gate, nothing else changed. -/
def stepB : State → Event → State × List Effect := stepGate goGate

/-! ## (A): the narrowed gate, and each stale passed attester rejoined before any gate is read -/

/-- Each passed attester whose join or own evidence is stale (`settlePass`'s first case for a passed task,
`Step.lean:505-508`), read on the state the pass begins with, rejoined before the pass reads any gate, as `rerunDone`
reruns the done attesters (`Step.lean:568-570`). -/
def rejoinStalePassed (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else
    let s0 := st.s
    s0.tasks.foldl (fun acc t =>
      if !implements t && (joinInputs s0.tasks t).2 && t.state == TaskPassed &&
          (!joinedCurrent s0.tasks t || ownEvidenceStale s0 t) && t.«at» != 0 then
        rejoinAttester acc (taskIndex acc.s.tasks t.id).1
      else acc) st

/-- `settleRounds` (`Step.lean:579-584`) over a whole pass `pass`. -/
def settleRoundsP (pass : Stepping → Stepping) : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := pass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else settleRoundsP pass fuel next

/-- `settleAttestations` (`Step.lean:591-592`) over a whole pass `pass`. -/
def settleAttP (pass : Stepping → Stepping) (st : Stepping) : Stepping :=
  settleRoundsP pass (st.s.tasks.length + 1) st

/-- `report` (`Step.lean:671-849`) over the gate `gate` and the settle of the attestations `settleAtt`: word for word
`Faults/ProgressMergedGateWaits.reportGate` but its last settle. -/
def reportP (gate : Stepping → Nat → Bool × Stepping) (settleAtt : Stepping → Stepping) (s : State)
    («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
    let st := settleAtt st
    (st.s, st.effects)

/-- `step` (`Step.lean:1120-1131`) over the gate `gate` and the settle of the attestations `settleAtt`. -/
def stepP (gate : Stepping → Nat → Bool × Stepping) (settleAtt : Stepping → Stepping) (s : State) (e : Event) :
    State × List Effect :=
  if e.kind == EventReport then reportP gate settleAtt s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEventGate gate s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAtt st) none)))
    (st.s, st.effects)
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

/-- The copy's pass over `stepP`: the rerun of the done attesters, then `settlePass`. -/
def passCopy (st : Stepping) : Stepping := settlePassGate mergeAttested (rerunDone st)

/-- (A)'s pass: the rerun of the done attesters, the rejoin of the stale passed attesters, then the pass over the
narrowed gate. -/
def passA (st : Stepping) : Stepping := settlePassGate narrowGate (rejoinStalePassed (rerunDone st))

/-- `stepP` over the copy's gate and pass: the control that `stepP` is the copy's step. -/
def stepCopyP : State → Event → State × List Effect := stepP mergeAttested (settleAttP passCopy)

/-- (A)'s step. -/
def stepA : State → Event → State × List Effect := stepP narrowGate (settleAttP passA)

/-! ## What Go's gate admits -/

/-- **Go's gate admits exactly a task done, verifying, or passed with its work on main** (`inputDone`,
`core/workflow/attest.go:223-225` at b67fe176, the copy's `Attest.lean:679-680`): a passed task off main holds the
gate. -/
theorem inputDone_iff (u : Task) :
    inputDone u = true ↔ u.state = TaskDone ∨ u.state = TaskVerifying ∨ (u.state = TaskPassed ∧ onMain u = true) := by
  unfold inputDone isDone standsOnMain stepsPassed
  by_cases hp : u.state = TaskPassed
  · simp [hp, TaskPassed, TaskDone, TaskVerifying]
  · by_cases hv : u.state = TaskVerifying
    · simp [hv]
    · by_cases hd : u.state = TaskDone
      · simp [hd]
      · simp [hp, hv, hd]

/-! ## The routes -/

open Workflow.Witnesses.NarrowedMainGate (run bFirst zAfter cAfter z0 c0 waitsU gate_wait_moves progressing_three)
open Workflow.Witnesses.RerunUnmerged (q0 q6)
open Workflow.Faults.MainGateStalls (stuck)

/-- **`stepP` is the copy's step on the route**: over the copy's gate and pass it ends `RerunUnmerged`'s route at `q6`. -/
theorem stepP_faithful : (run stepCopyP bFirst q0).getD 6 default = q6 := by
  decide +kernel

/-- **(A) on the route with the tester after the merge task: no stall.** Fact 1's pass rejoins `z` before it reads
`m`'s gate, so the narrowed gate stays shut (`z` runs); `m` never verifies; at the end no such configuration holds. -/
theorem a_tester_after_no_stall :
    (run stepA zAfter z0).all (fun s => (s.tasks.getD 1 default).state != TaskVerifying) = true ∧
      (((run stepA zAfter z0).getD 0 default).tasks.getD 2 default).wait = WaitJoin ∧
      ¬ FinishedAttesterUncovered ((run stepA zAfter z0).getD 6 default) :=
  ⟨by decide +kernel, by decide +kernel, Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- **(A) with the done tester: no stall.** `m` never verifies; once `a` passed again the rerun takes `c` (nothing
verifies), and at the end no such configuration holds. -/
theorem a_done_tester_no_stall :
    (run stepA cAfter c0).all (fun s => (s.tasks.getD 2 default).state != TaskVerifying) = true ∧
      (((run stepA cAfter c0).getD 6 default).tasks.getD 1 default).wait = WaitJoin ∧
      ¬ FinishedAttesterUncovered ((run stepA cAfter c0).getD 6 default) :=
  ⟨by decide +kernel, by decide +kernel, Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- The route's state after the merge's write, tester after the merge task. -/
def zMerged : State := NarrowedMainGate.mergedM zAfter z0

/-- **(B) on the route with the tester after the merge task: no stall.** Go's gate needs `a` finished, and `a` is passed
off main, so `m` waits; `m` never verifies; at the end no such configuration holds. -/
theorem b_tester_after_no_stall :
    (zMerged.tasks.getD 0 default).state = TaskPassed ∧ onMain (zMerged.tasks.getD 0 default) = false ∧
      (run stepB zAfter z0).all (fun s => (s.tasks.getD 1 default).state != TaskVerifying) = true ∧
      ¬ FinishedAttesterUncovered ((run stepB zAfter z0).getD 6 default) :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- **(B) with the done tester: no stall.** -/
theorem b_done_tester_no_stall :
    (run stepB cAfter c0).all (fun s => (s.tasks.getD 2 default).state != TaskVerifying) = true ∧
      (((run stepB cAfter c0).getD 6 default).tasks.getD 1 default).wait = WaitJoin ∧
      ¬ FinishedAttesterUncovered ((run stepB cAfter c0).getD 6 default) :=
  ⟨by decide +kernel, by decide +kernel, Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- **The aede configuration under (A) and (B) is rejoined** by the waiting rejoin before any gate read: `m` waits for
its join (M5). -/
theorem stuck_rejoins :
    ((closeFact stepA stuck 600 []).tasks.getD 1 default).wait = WaitJoin ∧
      ((closeFact stepB stuck 600 []).tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

/-- **Under (A) and (B) a task on main waiting at its gate there progresses**: at `NarrowedMainGate.waitsU` (`u` runs,
its report owed) each close leaves `m` waiting at its gate, and every open task has a next move. -/
theorem wait_progresses (reaches : Notice → Prop) :
    ((closeFact stepA waitsU 600 []).tasks.getD 1 default).wait = WaitAttestation ∧
      Progressing reaches (closeFact stepA waitsU 600 []) ∧
      ((closeFact stepB waitsU 600 []).tasks.getD 1 default).wait = WaitAttestation ∧
      Progressing reaches (closeFact stepB waitsU 600 []) := by
  have key : ∀ s ∈ [closeFact stepA waitsU 600 [], closeFact stepB waitsU 600 []],
      (s.tasks.getD 1 default).wait = WaitAttestation ∧
      s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default] ∧
      Finished (s.tasks.getD 0 default) = true ∧
      Attesting (s.tasks.getD 1 default) ∧ merges (s.tasks.getD 1 default) = true ∧
      s.tasks.getD 2 default ∈ s.tasks ∧ (s.tasks.getD 2 default).id ≠ (s.tasks.getD 1 default).id ∧
      stepsPassed (s.tasks.getD 2 default) = false ∧
      Idle (s.tasks.getD 2 default) ∧ ReportOwed s (s.tasks.getD 2 default) := by
    decide +kernel
  have prog : ∀ s ∈ [closeFact stepA waitsU 600 [], closeFact stepB waitsU 600 []],
      (s.tasks.getD 1 default).wait = WaitAttestation ∧ Progressing reaches s := by
    intro s hs
    obtain ⟨hw, hl, h0, hA, hm, hu, hne, hsp, hI, hR⟩ := key s hs
    have hu2 : NextMove reaches s (s.tasks.getD 2 default) := NextMove.report hI hR
    exact ⟨hw, progressing_three hl (fun hF => absurd (h0.symm.trans hF) (by decide))
      (fun _ => gate_wait_moves hA hm hw hu hne hsp hu2) (fun _ => hu2)⟩
  obtain ⟨hwA, hpA⟩ := prog _ (List.mem_cons_self ..)
  obtain ⟨hwB, hpB⟩ := prog _ (List.mem_cons_of_mem _ (List.mem_singleton_self _))
  exact ⟨hwA, hpA, hwB, hpB⟩

/-! ## (B) admits a passed attester on main whose evidence is stale; it cannot fail anything -/

open Workflow.Witnesses.NarrowedMainGate (Route mergedM joinAnswer zStart zRun mNeedsZ)
open Workflow.Witnesses.RerunUnmerged (owedOf aRun implReport readA prA aTask bTask mTask bOld mPass)

/-- The route's tester report, its read naming `a` and the inputs `xs`. -/
def testerReportX (R : Route) (xs : List Input) (key : String) (entry attempt : Int64) (commit verdict : String)
    (failed : List String) (aHead : String) : Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := R.z, generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", write := WriteWritten, record := "rec-" ++ key,
    version := 1, session := "s-b",
    read := { task := R.z, position := 1, entry, attempt, head := commit,
              inputs := [{ key := "a", head := aHead }] ++ xs } }

def joinFactX (stepFn : State → Event → State × List Effect) (R : Route) (s : State) (head : String)
    (inputs : List Input) («at» : Core.Time) : State :=
  closeFact stepFn (stepFn (joinAnswer R s head inputs) (NewAwaitAgent «at» (zStart R))).1 («at» + 10) []

/-- `NarrowedMainGate.run` with the tester's join and read also naming the inputs `xs`. -/
def runX (stepFn : State → Event → State × List Effect) (R : Route) (xs : List Input) (s0 : State) : List State :=
  let s1 := factOf stepFn s0 [.write (mergedM R s0)] 300 []
  let s2 := joinFactX stepFn R s1 "jb2" ([{ key := "a", head := "a1" }] ++ xs) 310
  let s3 := closeFact stepFn (stepFn (runActs stepFn s2
      [.write { s2 with openRuns := s2.openRuns ++ [zRun R 2] }, .event (NewDelivered 320 (owedOf s2 R.z))])
    (NewReport 330 (testerReportX R xs "b-2" 2 2 "hb2" VerdictFail ["a"] "a1"))).1 340 []
  let s3p := (stepFn s3 (NewPullRequest 350 { task := "a", pullRequest := prA, own := true, tells := true })).1
  let s4 := closeFact stepFn (stepFn (runActs stepFn s3p
      [.write { s3p with openRuns := s3p.openRuns ++ [aRun 2] }, .event (NewDelivered 400 (owedOf s3p "a"))])
    (NewReport 410 implReport)).1 420 []
  let s5 := joinFactX stepFn R (readA s4) "jb3" ([{ key := "a", head := "a2" }] ++ xs) 500
  let s6 := closeFact stepFn (stepFn (runActs stepFn s5
      [.write { s5 with openRuns := s5.openRuns ++ [zRun R 3] }, .event (NewDelivered 520 (owedOf s5 R.z))])
    (NewReport 530 (testerReportX R xs "b-3" 3 3 "hb3" VerdictPass [] "a2"))).1 540 []
  [s1, s2, s3, s3p, s4, s5, s6]

/-- `x`: implements, passed at `x2`, its own head read, its passed head on main. -/
def xTask : Task :=
  { (default : Task) with
    id := "x"
    line := aTask.line
    «at» := 1
    state := TaskPassed
    passedHead := "x2"
    joinedHead := "x2"
    joinedInputs := [{ key := "head:x", head := "x2" }]
    readComparedKnown := true
    passedHeadOnMain := true }

/-- `z`: tests `a` and `x`, passed, its passed head on main; its evidence of `x` is at `x1`, stale. -/
def zOnMain : Task :=
  { bTask with
    id := "z"
    state := TaskPassed
    needs := ["a", "x"]
    joinedInputs := [{ key := "a", head := "a1" }, { key := "x", head := "x1" }]
    passedHeadOnMain := true }

def mNeedsAXZ : Task :=
  { mTask with
    needs := ["a", "x", "z"]
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:m", head := "hm" }, { key := "x", head := "x2" },
      { key := "z", head := "hb" }] }

/-- `a` done off main (covered by `m` and `z` at `a1`), `x` and `z` passed on main, `z`'s evidence of `x` stale, `m` on
main after the merge's write: every task but `m` is finished, so Go's gate admits them all. -/
def h0 : State :=
  { z0 with
    tasks := [{ aTask with state := TaskDone }, mNeedsAXZ, xTask, zOnMain],
    evidence := [mPass, { bOld with attester := "z", sourceHead := "a1" }, { mPass with task := "x", sourceHead := "x2" },
      { bOld with task := "x", attester := "z", sourceHead := "x1" }] }

def hRoute : Route := { z := "z", zi := 3, mi := 1 }
def hxs : List Input := [{ key := "x", head := "x2" }]

def hB : List State := runX stepB hRoute hxs h0
def hA : List State := runX stepA hRoute hxs h0

/-- **(B) opens on a stale passed attester on main, and nothing reopens**: Go's gate admits every other task at fact 1
(`a` done, `x` and `z` passed on main), so `m` verifies; the same pass rejoins `z`, whose evidence of `x` is stale.
`z`'s failure of `a` is refused (`FAILED_INPUTS_ON_MAIN`: no step sends back a task whose work is on main, `z` itself,
`ownOnMainFailure`, `Attest.lean:482-483, 516-517`), so `a` never runs again, and at the end no such configuration
holds. Under (A) the same fact rejoins `z` first and `m` does not verify. -/
theorem b_on_main_attester_cannot_fail :
    (NarrowedMainGate.mergedM hRoute h0).tasks.all (fun u => u.id == "m" || inputDone u) = true ∧
      ((hB.getD 0 default).tasks.getD 1 default).state = TaskVerifying ∧
      ((hB.getD 0 default).tasks.getD 3 default).wait = WaitJoin ∧
      ((stepB (runActs stepB (hB.getD 1 default)
        [.write { (hB.getD 1 default) with openRuns := (hB.getD 1 default).openRuns ++ [zRun hRoute 2] },
         .event (NewDelivered 320 (owedOf (hB.getD 1 default) "z"))])
        (NewReport 330 (testerReportX hRoute hxs "b-2" 2 2 "hb2" VerdictFail ["a"] "a1"))).2.map
          (fun e => (e.kind, e.refuse.code))) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
      ((hB.getD 6 default).tasks.getD 0 default).state = TaskDone ∧
      ¬ FinishedAttesterUncovered (hB.getD 6 default) ∧
      hA.all (fun s => (s.tasks.getD 1 default).state != TaskVerifying) = true :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    Cx.not_finishedAttesterUncovered (by decide +kernel), by decide +kernel⟩

/-- info: 'Workflow.Witnesses.GateFixes.inputDone_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputDone_iff
/-- info: 'Workflow.Witnesses.GateFixes.stepP_faithful' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepP_faithful
/-- info: 'Workflow.Witnesses.GateFixes.a_tester_after_no_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms a_tester_after_no_stall
/-- info: 'Workflow.Witnesses.GateFixes.a_done_tester_no_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms a_done_tester_no_stall
/-- info: 'Workflow.Witnesses.GateFixes.b_tester_after_no_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms b_tester_after_no_stall
/-- info: 'Workflow.Witnesses.GateFixes.b_done_tester_no_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms b_done_tester_no_stall
/-- info: 'Workflow.Witnesses.GateFixes.stuck_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck_rejoins
/-- info: 'Workflow.Witnesses.GateFixes.wait_progresses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wait_progresses
/-- info: 'Workflow.Witnesses.GateFixes.b_on_main_attester_cannot_fail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms b_on_main_attester_cannot_fail

end Workflow.Witnesses.GateFixes
