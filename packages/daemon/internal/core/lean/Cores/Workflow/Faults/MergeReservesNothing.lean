import Cores.Workflow.StartAgentWhole

/-!
# MergeReservesNothing: a merge that never finds its merger's agent busy

#10082's rule, before LEGION's rule of 2026-12-18 03:02Z reached the core: `agentBusyUnder` answered "not busy" for a
step at a merge (`core/workflow/step.go:465` at #10082's head, removed by fd19e2255b24). The core reads that rule at two
call sites: the start the engine hands it (`awaitAgent`'s `startBusy`) and a move's entry (`enter`'s `agentBusy`). This
module plants the rule at each, as the copy's code with the guard put back (`awaitSkipping`, `enterSkipping`, which
take the steps whose agent the read skips).

The hand-off (`step`), in two states that meet every hypothesis of `handoff_decides_one_live_start`:

* Two merges of one plan stand at place 6 under the one merger claim `m`, the record listing both as running steps
  (`twoMerges`). The plant owes `a`'s merger start and then `b`'s: two live starts of the agent `m` (`fires`). The copy
  holds `b`'s start in a wait behind `a`'s.
* Task `a` stands at its merge and task `b` at its implementer step, the line naming the one planned agent `x` for both,
  which plan validation allows (`AgentOf`, `plan/validate.go:826`) (`mergeBesideWork`). The plant owes `a`'s merger
  start beside `b`'s live start of `x` (`fires_beside`). The copy holds `a`'s start in a wait.

The guarantee holds of the copy with no contract on how many tasks a plan merges (`copy_decides`) and refuses the plant
in both states (`refutes`, `refutes_beside`). `control`: the plant is the copy at every `AwaitAgent` whose start is not
a merge.

The entry (`entryStep`): the copy's `report`, whose moves on enter as `enterSkipping` does at a merge. In the state of
the Go test `TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime` (`mergeAndWork`: `a`'s merge runs on the merger's
agent `m`, and `b`'s implementer passes, which moves `b` into its own merge), the plant owes `b`'s merge at once, two
live starts of `m`, where the copy holds it in a wait (`fires_entry`); `StepKeepsOneLiveStart`, which the copy meets
(`copy_keeps`), refuses the plant (`refutes_entry`). `control_entry`: on a move into a tester's step whose agent another
task's run holds (`testAndWork`), the plant is the copy.

Each control can fail for its plant's reason: the plant widened to skip the read at every step (`wideStep`,
`wideEntryStep`) differs from the copy where the control's hypothesis holds (`wide_fails`, `entry_wide_fails`).
-/

namespace Workflow.Faults.MergeReservesNothing

open Workflow

/-- The copy's `awaitAgent`, but a start at a step `skips` names never reads its agent. -/
def awaitSkipping (skips : LineStep → Bool) (s : State) (at_ : Core.Time) (start : Owe) :
    State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let mut since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
    if w.episode == 0 then
      since := w.since
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if !(!skips step && startBusy s t step start.claim) then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

/-- The copy's `awaitAgent` with #10082's merge guard: a start at a merge never finds its agent busy. The guard of the
hand-off makes the step's phase the start's, so the plant reads the agent of every start that is not a merge. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect :=
  if start.phase == Merging then awaitSkipping (·.phase == Merging) s at_ start else Workflow.awaitAgent s at_ start

/-- The copy, but a start at a merge never reads its agent. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The hand-off plant widened to every step: no start reads its agent. -/
def wideStep (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitSkipping (fun _ => true) s e.«at» e.agentStart else Workflow.step s e

/-- The copy's `enter`, but the entry of a step `skips` names never reads its agent. -/
def enterSkipping (skips : LineStep → Bool) (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) : Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if !skips step && agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default

/-- The copy's `moveOn`, entering as `enterSkipping skips`. -/
def moveOnSkipping (skips : LineStep → Bool) (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enterSkipping skips st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The copy's `report`, whose moves on (a planner's, an implementer's, a retro's, a tester's or a step's pass) enter as
`enterSkipping skips`. -/
def reportSkipping (skips : LineStep → Bool) (s : State) («at» : Core.Time) (r : Report) :
    State × List Effect := Id.run do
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
    st := moveOnSkipping skips st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOnSkipping skips st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOnSkipping skips st ti carried ended worked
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

/-- The copy, but the entry of a report's move into a merge never reads its agent. -/
def entryStep (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportSkipping (·.phase == Merging) s e.«at» e.report else Workflow.step s e

/-- The entry plant widened to every step: no entry of a report's move reads its agent. -/
def wideEntryStep (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportSkipping (fun _ => true) s e.«at» e.report else Workflow.step s e

/-- The merger's start of task `id`: its merge step at place 6, on claim `m`. -/
def mergerStart (id : String) : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := id, place := 6, phase := Merging }

/-- Tasks `a` and `b` at their merge, both running steps of the record under the claim `m`. -/
def twoMerges : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with «at» := 6 }, { Witness.task with id := "b", «at» := 6 }],
    runningAgents := [{ task := "a", place := 6, agent := "", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 6, agent := "", claimAgent := "m", childrenHeld := false }] }

def handA : Event := NewAwaitAgent 300 (mergerStart "a")

def handB : Event := NewAwaitAgent 310 (mergerStart "b")

/-- The merge step and the implementer step of one line name the one planned agent `x`. -/
def lineX : List LineStep :=
  [Witness.stepOf Planning Planner "p", { Witness.stepOf Implementing Implementer "i" true with agent := "x" },
   Witness.stepOf Testing Tester "t", Witness.stepOf Reviewing Reviewer "v", Witness.stepOf Retro Implementer "i",
   { Witness.stepOf Merging Merger "m" with agent := "x" }]

/-- Task `a` at its merge and task `b` at its implementer step, both on the line `lineX`: `b` runs under the agent `x`
with no wait, a live start that reserves `x`. -/
def mergeBesideWork : State :=
  { Witness.at_ 6 with
    runningAgentsKnown := true,
    tasks := [{ Witness.task with line := lineX, «at» := 6 }, { Witness.task with id := "b", line := lineX, «at» := 2 }],
    runningAgents := [{ task := "a", place := 6, agent := "x", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }] }

/-- Guarantee 2 at a hand-off over a step function, as `handoff_decides_one_live_start` states it of the copy: where
the snapshot is whole and the occupants of the live starts but the handed task's are apart, a hand-off that answers
leaves at most one live start per agent. -/
def HandoffDecidesOneLiveStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s → RunningSnapshot s →
    OccupantsApartBut s e.agentStart.task →
    (∃ f ∈ (stepFn s e).2, f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → OneLiveStartPerAgent (stepFn s e).1

/-- The copy meets it. -/
theorem copy_decides : HandoffDecidesOneLiveStart Workflow.step :=
  fun s e he hd hsnap hap hf => ((handoff_decides_one_live_start s e he hd hsnap hap).2.2 hf).2

/-- The plant owes `a`'s merger start; after it, `b`'s hand-off meets the hypotheses, and the plant owes `b`'s start
too: two live starts of the merger agent `m`. The copy holds `b`'s start in a wait and keeps one live start. -/
theorem fires :
    (step twoMerges handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step twoMerges handA).1.tasks.map (·.id)).Nodup ∧ RunningSnapshot (step twoMerges handA).1 ∧
    OccupantsApartBut (step twoMerges handA).1 "b" ∧
    (step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step (step twoMerges handA).1 handB).1 ∧
    (Workflow.step (step twoMerges handA).1 handB).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (Workflow.step (step twoMerges handA).1 handB).1 := by
  decide +kernel

/-- CLOSED: guarantee 2 refuses the plant: `b`'s hand-off meets its hypotheses, and the plant's answer leaves two live
starts of one agent. -/
theorem refutes : ¬ HandoffDecidesOneLiveStart step := by
  intro h
  obtain ⟨-, hd, hsnap, hap, -, hno, -, -⟩ := fires
  exact hno (h _ handB rfl hd hsnap hap ⟨(step (step twoMerges handA).1 handB).2.getD 0 default, by decide +kernel,
    Or.inl (by decide +kernel)⟩)

/-- The plant owes `a`'s merger start while `b`'s live start holds the agent `x` that start runs as: two live starts
of `x`. The state meets the hypotheses; the copy holds `a`'s start in a wait and keeps one live start. -/
theorem fires_beside :
    (mergeBesideWork.tasks.map (·.id)).Nodup ∧ RunningSnapshot mergeBesideWork ∧
    OccupantsApartBut mergeBesideWork "a" ∧
    (step mergeBesideWork handA).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OneLiveStartPerAgent (step mergeBesideWork handA).1 ∧
    (Workflow.step mergeBesideWork handA).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    OneLiveStartPerAgent (Workflow.step mergeBesideWork handA).1 := by
  decide +kernel

/-- CLOSED: guarantee 2 refuses the plant beside another step's live start of the merger's agent. -/
theorem refutes_beside : ¬ HandoffDecidesOneLiveStart step := by
  intro h
  obtain ⟨hd, hsnap, hap, -, hno, -, -⟩ := fires_beside
  exact hno (h _ handA rfl hd hsnap hap ⟨(step mergeBesideWork handA).2.getD 0 default, by decide +kernel,
    Or.inl (by decide +kernel)⟩)

/-- The control: the plant is the copy at every `AwaitAgent` whose start is not a merge. -/
theorem control {s : State} {e : Event} (hm : e.agentStart.phase ≠ Merging) : step s e = Workflow.step s e := by
  unfold step awaitAgent
  by_cases he : (e.kind == EventAwaitAgent) = true
  · have hm' : ¬ (e.agentStart.phase == Merging) = true := by simpa using hm
    have he' : e.kind = EventAwaitAgent := by simpa using he
    rw [if_pos he, if_neg hm', step_awaitAgent_eq he']
  · rw [if_neg he]

/-- The control can fail for the plant's reason: the plant widened to every step answers a busy implementer's
hand-off, a start the control's hypothesis admits, otherwise than the copy, which holds it in a wait. -/
theorem wide_fails :
    C5Witness.implStart.phase ≠ Merging ∧
      wideStep C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart) ≠
        Workflow.step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart) := by
  decide +kernel

/-- A task's line: its implementer's step under the claim `impl`, then its merge under the one merger claim `m`. -/
def implMerge (impl : String) : List LineStep :=
  [Witness.stepOf Implementing Implementer impl true, Witness.stepOf Merging Merger "m"]

/-- The state of the Go test `TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime`, read from the record's running
agents: `a`'s merge runs under the merger's claim `m`, its run entered and its occupant recorded; `b` runs its
implementer's step under `ib`. -/
def mergeAndWork : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "b1" },
    tasks := [{ (default : Task) with id := "a", line := implMerge "ia", «at» := 2, state := TaskRunning,
                                      passedHead := "a1" },
              { (default : Task) with id := "b", line := implMerge "ib", «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 2, role := Merger, claim := "m", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 1,
                                    given := true }],
    lastEffect := 10, runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "m", childrenHeld := false },
                      { task := "b", place := 1, agent := "", claimAgent := "ib", childrenHeld := false }] }

/-- `b`'s implementer passes its entry 1 at `b1`. -/
def bPass : Report :=
  { (default : Report) with
    key := "impl-b-pass", claim := "ib", role := Implementer, task := "b", generation := 3, serving := 3, entry := 1,
    commit := "b1", summary := "implemented", record := "rec-impl-b", version := 1, body := "{\"head\":\"b1\"}",
    session := "s-impl-b" }

theorem mergeAndWorkInv : AgentInv mergeAndWork := by
  refine ⟨?_, ?_, ?_⟩ <;> first | decide +kernel | (unfold C5Frames.DistinctTasks; decide +kernel)

/-- The plant owes `b`'s merge at its move while `a`'s merge runs on the merger's agent `m`: two live starts of `m`.
The copy holds `b`'s merge in a wait and keeps one live start. -/
theorem fires_entry :
    (entryStep mergeAndWork (NewReport 200 bPass)).2.any
        (fun f => f.kind == EffectOweTask && f.owe.task == "b" && f.owe.place == 2) = true ∧
      ¬ OneLiveStartPerAgent (entryStep mergeAndWork (NewReport 200 bPass)).1 ∧
      (Workflow.step mergeAndWork (NewReport 200 bPass)).2.any
        (fun f => f.kind == EffectAwaitAgent && f.owe.task == "b" && f.owe.place == 2) = true ∧
      OneLiveStartPerAgent (Workflow.step mergeAndWork (NewReport 200 bPass)).1 := by
  decide +kernel

/-- The copy meets `StepKeepsOneLiveStart`. -/
theorem copy_keeps : StepKeepsOneLiveStart Workflow.step := step_keeps_one_live_start

/-- CLOSED: `StepKeepsOneLiveStart` refuses the entry plant: `mergeAndWork` meets the invariant, and the plant's answer
to `b`'s pass leaves two live starts of one agent. -/
theorem refutes_entry : ¬ StepKeepsOneLiveStart entryStep :=
  fun h => fires_entry.2.1 (h mergeAndWork (NewReport 200 bPass) mergeAndWorkInv)

/-- A task's line: its implementer's step under the claim `impl`, then a tester's step under the one claim `t`. -/
def implTest (impl : String) : List LineStep :=
  [Witness.stepOf Implementing Implementer impl true, Witness.stepOf Testing Tester "t"]

/-- `a` runs its tester's step under the claim `t`, its run entered and its occupant recorded; `b` runs its
implementer's step under `ib`. -/
def testAndWork : State :=
  { mergeAndWork with
    tasks := [{ (default : Task) with id := "a", line := implTest "ia", «at» := 2, state := TaskRunning },
              { (default : Task) with id := "b", line := implTest "ib", «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 1,
                                    given := true }],
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "t", childrenHeld := false },
                      { task := "b", place := 1, agent := "", claimAgent := "ib", childrenHeld := false }] }

/-- The entry plant's control: `b`'s pass moves it into a tester's step whose agent `a`'s run holds, a move into a step
that is not a merge, and the plant is the copy. -/
theorem control_entry :
    entryStep testAndWork (NewReport 200 bPass) = Workflow.step testAndWork (NewReport 200 bPass) := by
  decide +kernel

/-- The entry control can fail for the plant's reason: there the copy holds `b`'s test in a wait, and the plant widened
to every step owes it. -/
theorem entry_wide_fails :
    (Workflow.step testAndWork (NewReport 200 bPass)).2.any
        (fun f => f.kind == EffectAwaitAgent && f.owe.task == "b") = true ∧
      (wideEntryStep testAndWork (NewReport 200 bPass)).2.any
        (fun f => f.kind == EffectOweTask && f.owe.task == "b") = true := by
  decide +kernel

/-- info: 'Workflow.Faults.MergeReservesNothing.copy_decides' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_decides
/-- info: 'Workflow.Faults.MergeReservesNothing.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.MergeReservesNothing.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeReservesNothing.fires_beside' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_beside
/-- info: 'Workflow.Faults.MergeReservesNothing.refutes_beside' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_beside
/-- info: 'Workflow.Faults.MergeReservesNothing.wide_fails' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wide_fails
/-- info: 'Workflow.Faults.MergeReservesNothing.fires_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_entry
/-- info: 'Workflow.Faults.MergeReservesNothing.refutes_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_entry
/-- info: 'Workflow.Faults.MergeReservesNothing.control_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_entry
/--
info: 'Workflow.Faults.MergeReservesNothing.entry_wide_fails' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms entry_wide_fails

end Workflow.Faults.MergeReservesNothing
