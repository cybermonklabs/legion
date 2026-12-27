import Cores.Workflow.Proofs

/-!
# OweLeavesPlace: a lost role's stale report taken, its owe left behind

LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3): a step whose role or model is gone fails to start, and
the start the core owes stays in `Owed` with no run. Two fixes keep that owe from being misread, and with them `runsAt`
counts only a task that runs its step (`runsStep`):

1. a task that leaves a place moots each start still owed to it there, no longer wanted (`moveOn`, `returnWork` and
   `returnInput`, through `leftFrom`);
2. a report read against a run whose entry is below a start owed at that task's place and role is refused
   `HANDOFF_RUN_SUPERSEDED`, its key unspent (rule 7a).

`reportWith` is the copy's `report` with five switches: whether rule 7a is read, whether rule 9a is read, the `runsAt`
rule 8 reads (and, without rule 9a, `current` at step), rule 9a's run condition, and the move on the passing phases
call. The plants:

- `before`: as at #10082's 0d2156a2: no rule 7a, no rule 9a, `runsAtBefore` (any running task at the phase and role
  counts) and `moveOnBefore` (a move on leaves the owes of the place it leaves).
- `countsAnyTask`: the copy, but every running task at the phase and role counts, one waiting for its agent or holding
  a refused start among them: for rule 8's `runsAt`, and for rule 9a's run in place of the reporting task's own
  (`runsStep`).

A refused start that counts plants nothing either statement can see: in rule 9a the reporting task's own
refused start at its place is rule 7a's first (the same place, role and run), and in rule 8 it changes only which 409
refusal answers, which R9's rule 8a clause leaves open (`∃ code`). The Go table `TestOweLeavesPlaceTable` holds it: its
rows "(iii) rule 8: a report of another entry where only a refused start stands at its role is refused
HANDOFF_NOT_CURRENT_PHASE, unspent" and the two "(iii) rule 8 control" rows.

Path (a), `stale`: task `a` stands at its tester place 3 again; the start owed there at entry 2 (`owedT`) has no run,
and the record still holds the tester's run of entry 1. The old tester claim reports entry 1 with a pass. The copy
refuses it `HANDOFF_RUN_SUPERSEDED`, unspent, and `owedT` stays with `a` at place 3 (`control_owe_stays`). `before`
takes it: `a` moves to place 4 and `owedT` stays open with `a` away from place 3 (`fires_a`). `refutes_a`: R9's rule 7a
clause refuses `before`.

Path (b), `twoTasks`: task `a`'s checker start at place 1 is owed at entry 2 with no run (`owedA`); task `b` stands at
its own checker step, waiting for its agent (a held start), the run of entry 1 its checker's last there. The checker
claim of `b`'s run reports a pass of it. `b` has no current run at its place: rule 9a refuses it
`HANDOFF_NOT_CURRENT_STEP`, unspent. `countsAnyTask` counts `b` itself, takes the report as the current step's and moves
`b` on to its step `x` (`fires_b`). `refutes_b`: R9's clause 3a refuses `countsAnyTask`.

Controls: where the task's own run of the owed entry is in the record, a report of it is taken as before the decision,
and `before` is the copy (`control_current_a`); where `b` runs its own step, its report is current and `countsAnyTask` is
the copy (`control_current_b`); and an owe at the place its task stands at stays where the step does not move that task
(`control_owe_stays`).
-/

namespace Workflow.Faults.OweLeavesPlace

open Workflow

/-- `runsAt` before the decision: any running task standing at `p` with `role` on its place counts. -/
def runsAtBefore (s : State) (p : Phase) (role : String) : Bool := Id.run do
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role then
      return true
  return false

/-- `moveOn` before the decision: it writes the task's next place and keeps the owes of the place it left. -/
def moveOnBefore (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
  Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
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

/-- Rule 9a with the run condition `owns`: outside rule 9a where `t`'s own place is no active place; else `r` is of an
active place of `t`, `owns` holds, and `r`'s own run of `r.role`, where one is found, ran at an active place of `t`. The
copy's `reportPlaced` is `placedWith (copyOwns s t place r.role)`. -/
def placedWith (owns : Bool) (s : State) (t : Task) (place : Int64) (r : Report) : Bool :=
  !activePlace t t.id t.«at» ||
    (activePlace t t.id place && owns &&
      (!(reportedRun s r).2 || (reportedRun s r).1.role != r.role ||
        activePlace t (reportedRun s r).1.task (reportedRun s r).1.place))

/-- The copy's run condition of rule 9a: `t` runs its step at `place` (`runsStep`). -/
def copyOwns (s : State) (t : Task) (place : Int64) (_ : String) : Bool :=
  !(stepAt t place).2 || runsStep s t place (stepAt t place).1

/-- The copy's `report` with rule 7a read or not (`rule7a`), rule 9a read or not (`place9a`), the `runsAt` rule 8 reads
and, without rule 9a, `current` at step (`runs`), rule 9a's run condition (`owns`) and the move on its passing phases
call (`move`). -/
def reportWith (rule7a place9a : Bool) (runs : State → Phase → String → Bool)
    (owns : State → Task → Int64 → String → Bool)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping)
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
  let place := reportPlace s t r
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
  if rule7a && superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runs s stands r.role then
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
  if !rerun && place9a && reported == stands && !placedWith (owns s t place r.role) s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := (reported == stands && (place9a || stands != StepPhase || runs s StepPhase r.role)) || rerun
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
<<<<<<< HEAD
    let words := returnRefusal s.issue t (reportReturnSite t place rerun reviews current r) reported r.returnTo
||||||| merged common ancestors
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
=======
    let words := returnRefusal s.issue t place reported r.returnTo
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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

<<<<<<< HEAD
  row := { row with reviews := reviewHistory s t row r.role }
||||||| merged common ancestors
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
=======
  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report,
                             record := row.record }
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
<<<<<<< HEAD
  let mut answeredRound : Core.EffectID := 0
  if phase == Planning || phase == Retro then
    st := if rerun then rerunPassed st ti place worked else move st ti carried ended worked
  else if phase == Implementing then
||||||| merged common ancestors
  if stands == Planning || stands == Retro then
    st := move st ti carried ended worked
  else if stands == Implementing then
=======
  if stands == Planning || stands == Retro then
    st := move st ti carried ended worked
  else if implementationCompletion t stands r.verdict then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
<<<<<<< HEAD
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if rerun then
      st := rerunPassed st ti place worked
||||||| merged common ancestors
      st := tellPullRequestAtAnotherHead st t r.commit pr
=======
      st := tellPullRequestAtAnotherHead st t row pr
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    else if appliesImplementation pr then
      st := move st ti carried ended worked
<<<<<<< HEAD
  else if phase == Testing || phase == StepPhase then
||||||| merged common ancestors
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
=======
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.verdict == VerdictPass then
      st := if rerun then rerunPassed st ti place worked else move st ti carried ended worked
    else if r.verdict == VerdictFail then
      if rerun && onMain t then
        st := rerunPassed st ti place worked
      else
        if rerun then
          st := clearReruns st ti
        st := returnWork st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    let (episode, st') := clearRound st ti
    answeredRound := episode
    st := settleRound st' ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := pr.repo, number := pr.number } }).2
  st := settleAttestations st
  -- The prior round episode stays open in the table until the other effects, a next round's open included, are applied:
  -- its `answered` close is the report's last effect (Go `core/workflow/step.go:293-299` at c2101c3a).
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

/-- The copy as at #10082's 0d2156a2: no rule 7a or 9a, every running task counts for `runsAt`, and a move on keeps the
owes of the place it leaves. -/
def before (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportWith false false runsAtBefore copyOwns moveOnBefore s e.«at» e.report
  else Workflow.step s e

/-- The copy, but every running task at the phase and role counts, one waiting for its agent or holding a refused start
among them: for rule 8's `runsAt` and for rule 9a's run. -/
def countsAnyTask (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then
    reportWith true true runsAtBefore (fun s t _ role => runsAtBefore s (standing t) role) moveOn s e.«at» e.report
  else Workflow.step s e

/-! ## Path (a): a stale report at a place its task returned to -/

/-- The tester's start owed to task `a` at place 3, entry 2: refused, its run not in the record. -/
def owedT : Owed := { effect := 9, claim := "t", task := "a", place := 3, role := Tester, entry := 2 }

/-- Task `a` at its tester place 3 again, `owedT` owed, the tester's run of entry 1 still in the record. -/
def stale : State := { Witness.at_ 3 with owed := [owedT], lastEffect := 9 }

/-- The old tester claim's report of entry 1, a pass. -/
def staleReport : Report := Witness.tester VerdictPass

/-- The copy refuses the stale report `HANDOFF_RUN_SUPERSEDED`, unspent, and changes nothing else; `before` takes it,
moves `a` to place 4 and leaves `owedT` open with `a` away from place 3. -/
theorem fires_a :
    (Workflow.step stale (NewReport 200 staleReport)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_RUN_SUPERSEDED")] ∧
    (Workflow.step stale (NewReport 200 staleReport)).1 = { stale with lastEffect := stale.lastEffect + 1 } ∧
    (before stale (NewReport 200 staleReport)).2.any (·.kind == EffectEndStep) = true ∧
    owedT ∈ (before stale (NewReport 200 staleReport)).1.owed ∧
    ((before stale (NewReport 200 staleReport)).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

/-- CLOSED: R9's rule 7a clause refuses `before`: `stale`'s report is read against a superseded run, and `before`'s
answer is no lone refusal. -/
theorem refutes_a : ¬ ValidReportAdvances before := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, h38, -⟩ := ValidReportAdvances.at h stale 200 staleReport
  obtain ⟨-, f, hf, -⟩ := h38 (by decide +kernel)
  have hl : (before stale (NewReport 200 staleReport)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- Control: the copy keeps an owe at the place its task stands at where the step does not move the task: after its
refusal `owedT` is still owed and `a` still stands at place 3. -/
theorem control_owe_stays :
    owedT ∈ (Workflow.step stale (NewReport 200 staleReport)).1.owed ∧
    ((Workflow.step stale (NewReport 200 staleReport)).1.tasks.getD 0 default).«at» = 3 := by
  decide +kernel

/-- Task `a` at place 3, the tester's run of entry 2 in the record and its start owed. -/
def fresh : State :=
  { Witness.at_ 3 with
    runs := Witness.runs.take 2 ++ [Witness.run 3 Tester "t" 2],
    owed := [{ owedT with claim := "t" }], lastEffect := 9 }

/-- The tester's report of entry 2, a pass. -/
def freshReport : Report := { Witness.tester VerdictPass with key := "Tester-2", entry := 2 }

/-- Control: a report of the current run is taken as before the decision: the copy moves `a` on, and `before` gives
the same answer. -/
theorem control_current_a :
    (Workflow.step fresh (NewReport 200 freshReport)).2.any (·.kind == EffectEndStep) = true ∧
    ((Workflow.step fresh (NewReport 200 freshReport)).1.tasks.getD 0 default).«at» = 4 ∧
    before fresh (NewReport 200 freshReport) = Workflow.step fresh (NewReport 200 freshReport) := by
  decide +kernel

/-! ## Path (b): a report made current by a refused start -/

def checkerA : LineStep := Witness.stepOf StepPhase "checker" "c"
def checkerB : LineStep := Witness.stepOf StepPhase "checker" "c2"
def xStep : LineStep := Witness.stepOf StepPhase "x" "xc"

def runOf (task : String) (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task, place, role, claim, entry, given := true }

/-- Task `a`'s checker start owed at place 1, entry 2: refused, its run not in the record. -/
def owedA : Owed := { effect := 9, claim := "c", task := "a", place := 1, role := "checker", entry := 2 }

/-- Task `b` at its own checker step, waiting for `bWait`. -/
def taskB (bWait : String) : Task :=
  { (default : Task) with id := "b", line := [checkerB, xStep], state := TaskRunning, «at» := 1, wait := bWait }

/-- `runs` and `owed` on the plan: task `a` at its checker step, task `b` at its own checker step, waiting for `bWait`. -/
def pair (bWait : String) (runs : List Run) (owed : List Owed) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks := [{ (default : Task) with id := "a", line := [checkerA], state := TaskRunning, «at» := 1 }, taskB bWait],
    runs, owed, lastEffect := 9 }

/-- `a`'s checker start refused at entry 2 (`owedA`), its run of entry 1 the record's last there; `b` waits for its
agent at its checker step, its run of entry 1 the record's last there. -/
def twoTasks : State := pair WaitAgent [runOf "a" 1 "checker" "c" 1, runOf "b" 1 "checker" "c2" 1] [owedA]

/-- The checker claim of `b`'s run reports a pass. -/
def bReport : Report :=
  { (default : Report) with
    key := "checker-b-1", claim := "c2", role := "checker", task := "b", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictPass, record := "rec", version := 1, session := "s" }

/-- The copy refuses `b`'s report `HANDOFF_NOT_CURRENT_STEP`, unspent (`b` has no current run at its place), and
`owedA` stays with `a` at place 1; `countsAnyTask` takes it as the current step's and moves `b` on to its step `x`. -/
theorem fires_b :
    (Workflow.step twoTasks (NewReport 200 bReport)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] ∧
    (appliedOf (Workflow.step twoTasks (NewReport 200 bReport)).1.applied bReport.key).2 = false ∧
    owedA ∈ (Workflow.step twoTasks (NewReport 200 bReport)).1.owed ∧
    (countsAnyTask twoTasks (NewReport 200 bReport)).2.any (·.kind == EffectEndStep) = true ∧
    ((countsAnyTask twoTasks (NewReport 200 bReport)).1.tasks.getD 1 default).«at» = 2 := by
  decide +kernel

/-- CLOSED: R9's clause 3a refuses `countsAnyTask`: `b`'s report is a stale attempt by place and run, `b` having no
current run at its place, and `countsAnyTask`'s answer is no lone refusal. -/
theorem refutes_b : ¬ ValidReportAdvances countsAnyTask := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h39, -⟩ := ValidReportAdvances.at h twoTasks 200 bReport
  obtain ⟨-, f, hf, -⟩ := h39 (by decide +kernel)
  have hl : (countsAnyTask twoTasks (NewReport 200 bReport)).2.length = 1 := by rw [hf]; rfl
  exact absurd hl (by decide +kernel)

/-- `b` runs its own checker step: it waits for nothing. -/
def running : State := pair "" [runOf "a" 1 "checker" "c" 1, runOf "b" 1 "checker" "c2" 1] [owedA]

/-- Control: where `b` runs its own step, its report is current as before the decision, and `countsAnyTask` is the
copy. -/
theorem control_current_b :
    (Workflow.step running (NewReport 200 bReport)).2.any (·.kind == EffectEndStep) = true ∧
    countsAnyTask running (NewReport 200 bReport) = Workflow.step running (NewReport 200 bReport) := by
  decide +kernel

/-- info: 'Workflow.Faults.OweLeavesPlace.fires_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_a
/-- info: 'Workflow.Faults.OweLeavesPlace.refutes_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_a
/-- info: 'Workflow.Faults.OweLeavesPlace.control_owe_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owe_stays
/-- info: 'Workflow.Faults.OweLeavesPlace.control_current_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_current_a
/-- info: 'Workflow.Faults.OweLeavesPlace.fires_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_b
/-- info: 'Workflow.Faults.OweLeavesPlace.refutes_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_b
/-- info: 'Workflow.Faults.OweLeavesPlace.control_current_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_current_b

end Workflow.Faults.OweLeavesPlace
