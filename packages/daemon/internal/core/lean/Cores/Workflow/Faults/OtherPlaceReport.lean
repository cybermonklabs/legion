import Cores.Workflow.Proofs

/-!
# OtherPlaceReport: a report read as current by its phase alone, or by another task running its role

Rule 9a (doc.go): a report of the phase its task stands at is current only of the task's active place and of the task's
own current run there; any other is refused `HANDOFF_NOT_CURRENT_STEP`, its key unspent, and nothing moves. `byPhase` is
the copy's `step` with every report read by `reportByPhase`, the copy's `report` without rule 9a: it reads current by the
report's phase alone, and at step where any task runs the role, as main's core did at 7e7470c1
(`core/workflow/step.go:139-140`).

The first two witnesses are `MergedFailureEvidence.other_place_report_cleared` and `custom_place_report_cleared` of
`origin/infra-6532/g1-f3-wip` 654c9a16, there open counterexamples, here ported as planted faults on a task whose own pull
request is open, so the failure is a plain one:

- `other_place_report_cleared`: task `a` stands at its first testing place (role `other`); the tester's run of its second
  testing place reports a fail. `byPhase` takes it as the fail of the place `a` stands at and returns `a` there with its
  pass raised; the copy refuses it, the state as it was but for the effect allocator. `refutes_other_place`: R9's clause
  3a refuses `byPhase`. `other_place_control`: the tester's fail while `a` stands at the tester's place is taken by the
  copy, which runs that step again with the pass raised, and `byPhase` is the copy there.
- `custom_place_report_cleared`: `a` walks the deployment's roles `other next`, both at step, and task `z` runs `next` at
  its own place, so `runsAt` holds for `next`; `next`'s run of `a`'s second place reports a fail while `a` stands at its
  first. `refutes_custom_place` and `custom_place_control` as above.
- `waiting_report_cleared`: `a` stands at `next`'s place waiting for its agent, so it has no current run there, while `z`
  runs `next`; the report of `a`'s run there is refused by the copy and taken by `byPhase`. `refutes_waiting`; its control
  is `custom_place_control`, the same with `a`'s run open.
-/

namespace Workflow.Faults.OtherPlaceReport

open Workflow

/-- The copy's `report` without rule 9a: a report of its task's phase is current, at step where some task runs its role,
whichever place of the task it is of. -/
def reportByPhase (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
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
  let current := reported == stands && (stands != StepPhase || runsAt s StepPhase r.role)
  if current && t.wait == WaitJoin then
    return refuse st 409 "HANDOFF_JOIN_WAITING" (joinWaitingWords s.issue t.id)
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

/-- The copy's `step`, every report read by phase alone. -/
def byPhase (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportByPhase s e.«at» e.report else Workflow.step s e

def runOf (task : String) (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task, place, role, claim, entry, given := true }

/-- LEG-7 with `tasks` and `runs`, its pull request open at `h2`. -/
def issueWith (tasks : List Task) (runs : List Run) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks, runs }

/-! ## Two testing places of one task -/

def otherTester : LineStep :=
  { (default : LineStep) with phase := Testing, role := "other", claim := "other-worker", type := TypeTesting }
def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", type := TypeTesting }

/-- Task `a` at its testing place `at` of `other tester`, with `runs`. -/
def testingAt («at» : Int64) (runs : List Run) : State :=
  issueWith [{ (default : Task) with id := "a", line := [otherTester, tester], «at», state := TaskRunning }] runs

/-- `a` at its first testing place, the other role's run open there and the tester's run of place 2 behind it. -/
def otherPlaceState : State := testingAt 1 [runOf "a" 1 "other" "other-worker" 1, runOf "a" 2 Tester "tester" 1]

/-- The tester's fail of its run of entry 1. -/
def testerFail : Report :=
  { (default : Report) with
    key := "tester-fail", claim := "tester", role := Tester, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictFail, summary := "tests fail", body := "{\"head\":\"h2\"}", record := "rec-t",
    version := 1, session := "s-t" }

/-- The copy refuses the tester's fail of place 2 `HANDOFF_NOT_CURRENT_STEP`, the state as it was but for the
allocator; `byPhase` takes it as the fail of place 1, spends its key and returns `a` to place 1 with its pass raised. -/
theorem other_place_report_cleared :
    (Workflow.step otherPlaceState (NewReport 200 testerFail)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (Workflow.step otherPlaceState (NewReport 200 testerFail)).1 =
      { otherPlaceState with lastEffect := otherPlaceState.lastEffect + 1 } ∧
    (appliedOf (byPhase otherPlaceState (NewReport 200 testerFail)).1.applied testerFail.key).2 = true ∧
    ((byPhase otherPlaceState (NewReport 200 testerFail)).1.tasks.getD 0 default).«at» = 1 ∧
    ((byPhase otherPlaceState (NewReport 200 testerFail)).1.tasks.getD 0 default).pass = 1 := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `byPhase`: the tester's fail is a stale attempt by place, and `byPhase`'s answer is no
lone refusal. -/
theorem refutes_other_place : ¬ ValidReportAdvances byPhase := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39⟩ := ValidReportAdvances.at h otherPlaceState 200 testerFail
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (byPhase otherPlaceState (NewReport 200 testerFail)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- `a` at the tester's place 2, the tester's run of entry 1 open there. -/
def otherPlaceControlState : State := testingAt 2 [runOf "a" 1 "other" "other-worker" 1, runOf "a" 2 Tester "tester" 1]

/-- Control: the tester's fail of the place `a` stands at is taken: the copy runs that step again with the pass raised,
and `byPhase` is the copy. -/
theorem other_place_control :
    (Workflow.step otherPlaceControlState (NewReport 200 testerFail)).2.all (·.kind != EffectRefuse) = true ∧
    ((Workflow.step otherPlaceControlState (NewReport 200 testerFail)).1.tasks.getD 0 default).«at» = 2 ∧
    ((Workflow.step otherPlaceControlState (NewReport 200 testerFail)).1.tasks.getD 0 default).pass = 1 ∧
    byPhase otherPlaceControlState (NewReport 200 testerFail) =
      Workflow.step otherPlaceControlState (NewReport 200 testerFail) := by
  decide +kernel

/-! ## Two custom places, a second task running the later role -/

def customOther : LineStep := { (default : LineStep) with phase := StepPhase, role := "other", claim := "other-worker" }
def customNext : LineStep := { (default : LineStep) with phase := StepPhase, role := "next", claim := "next-agent" }

/-- Task `a` at place `at` of `other next`, and task `z` running `next` at its own place on its own agent, with `runs`
and `z`'s run of entry 2. -/
def customAt («at» : Int64) (runs : List Run) : State :=
  issueWith [{ (default : Task) with id := "a", line := [customOther, customNext], «at», state := TaskRunning },
    { (default : Task) with id := "z", line := [{ customNext with claim := "z-next" }], «at» := 1, state := TaskRunning }]
    (runs ++ [runOf "z" 1 "next" "z-next" 2])

/-- `a` at its first place, the other role's run open there and `next`'s run of place 2 behind it. -/
def customPlaceState : State := customAt 1 [runOf "a" 1 "other" "other-worker" 1, runOf "a" 2 "next" "next-agent" 1]

/-- `next`'s fail of its run of entry 1 on `a`. -/
def nextFail : Report :=
  { (default : Report) with
    key := "next-fail", claim := "next-agent", role := "next", task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictFail, summary := "next fails a" }

/-- The copy refuses `next`'s fail of `a`'s place 2 `HANDOFF_NOT_CURRENT_STEP`, the state as it was but for the
allocator; `byPhase`, whose `runsAt` reads `z`'s place, takes it as the fail of place 1 and returns `a` there with its
pass raised. -/
theorem custom_place_report_cleared :
    (Workflow.step customPlaceState (NewReport 200 nextFail)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (Workflow.step customPlaceState (NewReport 200 nextFail)).1 =
      { customPlaceState with lastEffect := customPlaceState.lastEffect + 1 } ∧
    runsAt customPlaceState StepPhase "next" = true ∧
    (appliedOf (byPhase customPlaceState (NewReport 200 nextFail)).1.applied nextFail.key).2 = true ∧
    ((byPhase customPlaceState (NewReport 200 nextFail)).1.tasks.getD 0 default).«at» = 1 ∧
    ((byPhase customPlaceState (NewReport 200 nextFail)).1.tasks.getD 0 default).pass = 1 := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `byPhase` on the custom places. -/
theorem refutes_custom_place : ¬ ValidReportAdvances byPhase := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39⟩ := ValidReportAdvances.at h customPlaceState 200 nextFail
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (byPhase customPlaceState (NewReport 200 nextFail)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- `a` at `next`'s place 2, `next`'s run of entry 1 open there. -/
def customPlaceControlState : State := customAt 2 [runOf "a" 2 "next" "next-agent" 1]

/-- Control: `next`'s fail of the place `a` stands at is taken: the copy runs that step again with the pass raised (no
step before it implements), and `byPhase` is the copy. -/
theorem custom_place_control :
    (Workflow.step customPlaceControlState (NewReport 200 nextFail)).2.all (·.kind != EffectRefuse) = true ∧
    ((Workflow.step customPlaceControlState (NewReport 200 nextFail)).1.tasks.getD 0 default).«at» = 2 ∧
    ((Workflow.step customPlaceControlState (NewReport 200 nextFail)).1.tasks.getD 0 default).pass = 1 ∧
    byPhase customPlaceControlState (NewReport 200 nextFail) =
      Workflow.step customPlaceControlState (NewReport 200 nextFail) := by
  decide +kernel

/-! ## A task that waits for its agent, a second task running its role -/

/-- `a` at `next`'s place 2, its start there held for its agent (no current run), `next`'s run of entry 1 behind the
held start; `z` runs `next` at its own place. -/
def waitingState : State :=
  let s := customAt 2 [runOf "a" 2 "next" "next-agent" 1]
  { s with tasks := s.tasks.set 0 { s.tasks.getD 0 default with wait := WaitAgent } }

/-- The copy refuses `next`'s fail of `a`'s run at place 2 `HANDOFF_NOT_CURRENT_STEP`, `a` having no current run there,
the state as it was but for the allocator; `byPhase`, whose `runsAt` reads `z`'s place, takes it as current and runs the
step again with `a`'s pass raised. -/
theorem waiting_report_cleared :
    (Workflow.step waitingState (NewReport 200 nextFail)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (Workflow.step waitingState (NewReport 200 nextFail)).1 =
      { waitingState with lastEffect := waitingState.lastEffect + 1 } ∧
    runsAt waitingState StepPhase "next" = true ∧
    (appliedOf (byPhase waitingState (NewReport 200 nextFail)).1.applied nextFail.key).2 = true ∧
    ((byPhase waitingState (NewReport 200 nextFail)).1.tasks.getD 0 default).pass = 1 := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `byPhase` on the waiting task. Its control is `custom_place_control`: the same with
`a`'s run open advances. -/
theorem refutes_waiting : ¬ ValidReportAdvances byPhase := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39⟩ := ValidReportAdvances.at h waitingState 200 nextFail
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (byPhase waitingState (NewReport 200 nextFail)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-! ## Another step of the same phase, and a role with no step and no run

t-g1-rhb's `Witnesses/UnstoodSamePhase.lean` (`origin/infra-6532/g1-rhb-inv` 6c8c23a5), ported: there each route reaches
a task waiting for its attestation at a step whose own row no report completed, a stall; here `byPhase` takes each
report and the copy refuses it. -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def testA : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }
def testB : LineStep := { (default : LineStep) with phase := Testing, role := "qa", claim := "q" }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `z` implements and merges, passed its implementation at `h1`, the read of its own head standing at `h1`; it stands at
its `qa` test, place 3; its own pull request is open at `h2`. -/
def z0 : Task :=
  { (default : Task) with
    id := "z", line := [implStep, testA, testB, mergeStep], «at» := 3, state := TaskRunning,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:z", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true }

def zRun (place : Int64) (role claim : String) (phase : Phase) : Run :=
  { (default : Run) with task := "z", place, role, claim, entry := 1, given := true, phase }

/-- Generation 3 of an attesting plan: `z`'s implementer and tester ran entry 1 and reported; its `qa` runs entry 1 of
place 3, its run open and its row not written. -/
def samePhaseState : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3, tasks := [z0],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", task := "z" },
    runs := [zRun 1 Implementer "i" Implementing, zRun 2 Tester "t" Testing, zRun 3 "qa" "q" Testing],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "z", place := 3, role := "qa", claim := "q", entry := 1 }],
    rows := [{ (default : Row) with task := "z", place := 1, role := Implementer, claim := "i", commit := "h1",
                                    completed := 100 },
             { (default : Row) with task := "z", place := 2, role := Tester, claim := "t", commit := "h2",
                                    verdict := VerdictPass, completed := 200 }] }

/-- The tester's report again on its run of place 2, entry 1: a pass at `h2`. -/
def testerAgain : Report :=
  { (default : Report) with
    key := "z-test-again", claim := "t", role := Tester, task := "z", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictPass, body := "tested" }

/-- The `qa`'s own report on its run of place 3, entry 1: a pass at `h2`, with no report body, since a test's report
is the tester's. -/
def qaReport : Report := { testerAgain with key := "z-qa", claim := "q", role := "qa", body := "" }

/-- The copy refuses the tester's report of place 2 `HANDOFF_NOT_CURRENT_STEP`, the state as it was but for the
allocator; `byPhase` takes it as current, completes the tester's row and moves `z` from its `qa` test, which leaves `z`
waiting for its attestation at place 3, whose row no report completed. -/
theorem same_phase_report_cleared :
    (Workflow.step samePhaseState (NewReport 250 testerAgain)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (Workflow.step samePhaseState (NewReport 250 testerAgain)).1 =
      { samePhaseState with lastEffect := samePhaseState.lastEffect + 1 } ∧
    ((byPhase samePhaseState (NewReport 250 testerAgain)).1.tasks.getD 0 default).«at» = 3 ∧
    ((byPhase samePhaseState (NewReport 250 testerAgain)).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (rowAt (byPhase samePhaseState (NewReport 250 testerAgain)).1.rows "z" 3 "qa").completed = 0 ∧
    (rowAt (byPhase samePhaseState (NewReport 250 testerAgain)).1.rows "z" 2 Tester).completed = 250 := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `byPhase` on the tester's report of another step of the same phase. -/
theorem refutes_same_phase : ¬ ValidReportAdvances byPhase := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39⟩ := ValidReportAdvances.at h samePhaseState 250 testerAgain
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (byPhase samePhaseState (NewReport 250 testerAgain)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- Control: the `qa`'s own report of the place `z` stands at is taken: `z` waits for its attestation at place 3, whose
row the report completed, and `byPhase` is the copy. -/
theorem same_phase_control :
    (Workflow.step samePhaseState (NewReport 250 qaReport)).2.all (·.kind != EffectRefuse) = true ∧
    ((Workflow.step samePhaseState (NewReport 250 qaReport)).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (rowAt (Workflow.step samePhaseState (NewReport 250 qaReport)).1.rows "z" 3 "qa").completed = 250 ∧
    byPhase samePhaseState (NewReport 250 qaReport) = Workflow.step samePhaseState (NewReport 250 qaReport) := by
  decide +kernel

/-- `y` implements and merges; its line is its implementer and its merge, so its implementation is its last step. It
stands at its implementation, its implementer's run open and its row not written; the read of its own head stands at
`h1`, its own pull request open at `h2`. -/
def y0 : Task :=
  { (default : Task) with
    id := "y", line := [implStep, mergeStep], «at» := 1, state := TaskRunning,
    joinedHead := "h1", joinedInputs := [{ key := "head:y", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true }

def noRunState : State :=
  { samePhaseState with
    tasks := [y0], rows := [],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", task := "y" },
    runs := [{ zRun 1 Implementer "i" Implementing with task := "y" }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "y", place := 1, role := Implementer, claim := "i", entry := 1 }] }

/-- A tester's pass on `y`, its claim `x` running no run of the issue, the tester no role of `y`'s line. -/
def testerNoRun : Report :=
  { (default : Report) with
    key := "y-x", claim := "x", role := Tester, task := "y", generation := 3, serving := 3, commit := "h2",
    verdict := VerdictPass }

/-- The implementer's own report on its run of `y`'s place 1. -/
def implReport : Report :=
  { testerNoRun with key := "y-i", claim := "i", role := Implementer, entry := 1, body := "implemented" }

/-- The copy refuses the tester's pass `HANDOFF_NOT_CURRENT_STEP`, the state as it was but for the allocator; `byPhase`
takes it as current and moves `y` from its implementation, its last step, so `y` waits for its attestation there. -/
theorem no_run_role_cleared :
    (Workflow.step noRunState (NewReport 250 testerNoRun)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (Workflow.step noRunState (NewReport 250 testerNoRun)).1 =
      { noRunState with lastEffect := noRunState.lastEffect + 1 } ∧
    ((byPhase noRunState (NewReport 250 testerNoRun)).1.tasks.getD 0 default).«at» = 1 ∧
    ((byPhase noRunState (NewReport 250 testerNoRun)).1.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `byPhase` on a role with no step and a claim with no run. -/
theorem refutes_no_run_role : ¬ ValidReportAdvances byPhase := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39⟩ := ValidReportAdvances.at h noRunState 250 testerNoRun
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (byPhase noRunState (NewReport 250 testerNoRun)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- Control: the implementer's own report of the place `y` stands at is taken, and `byPhase` is the copy. -/
theorem no_run_role_control :
    (Workflow.step noRunState (NewReport 250 implReport)).2.all (·.kind != EffectRefuse) = true ∧
    (rowAt (Workflow.step noRunState (NewReport 250 implReport)).1.rows "y" 1 Implementer).completed = 250 ∧
    byPhase noRunState (NewReport 250 implReport) = Workflow.step noRunState (NewReport 250 implReport) := by
  decide +kernel

/-- info: 'Workflow.Faults.OtherPlaceReport.other_place_report_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_place_report_cleared
/-- info: 'Workflow.Faults.OtherPlaceReport.refutes_other_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_other_place
/-- info: 'Workflow.Faults.OtherPlaceReport.waiting_report_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiting_report_cleared
/-- info: 'Workflow.Faults.OtherPlaceReport.refutes_waiting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_waiting
/-- info: 'Workflow.Faults.OtherPlaceReport.other_place_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_place_control
/--
info: 'Workflow.Faults.OtherPlaceReport.custom_place_report_cleared' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms custom_place_report_cleared
/-- info: 'Workflow.Faults.OtherPlaceReport.refutes_custom_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_custom_place
/-- info: 'Workflow.Faults.OtherPlaceReport.custom_place_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms custom_place_control
/-- info: 'Workflow.Faults.OtherPlaceReport.same_phase_report_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms same_phase_report_cleared
/-- info: 'Workflow.Faults.OtherPlaceReport.refutes_same_phase' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_same_phase
/-- info: 'Workflow.Faults.OtherPlaceReport.same_phase_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms same_phase_control
/-- info: 'Workflow.Faults.OtherPlaceReport.no_run_role_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_run_role_cleared
/-- info: 'Workflow.Faults.OtherPlaceReport.refutes_no_run_role' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_no_run_role
/-- info: 'Workflow.Faults.OtherPlaceReport.no_run_role_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_run_role_control

end Workflow.Faults.OtherPlaceReport
