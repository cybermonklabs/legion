import Cores.Workflow.OnMainRejoin

/-!
# OnMainWaitingPasses: the waiting rejoin that skips an attester whose own work is on main

LEGION's decision of 2026-12-19 02:28:59Z (`OnMainRejoin.lean`, `rejoins_waiting_on_main`): the settle's rejoin of a
task that implements nothing and waits for its attestation at a step whose work stands, where that work failed or
requested changes or its join is stale, takes such a task also where its own work is on main, as main's engine does
(`workflow/attestation.go:719` at 6ad3bb3e). The copy before the decision, as #10082's `core/workflow/attest.go` does
(`:984` at 1f57adef, `:1030` at 0d2156a2), skipped it (`!onMain t`), so the task fell through to the move on.

`waitState pull` (ProgressProof's heads case): `m` tests `a` and failed it before `m` ever passed (its passed head ""),
so it waits for its attestation with a current join of `a` at head-a1; its own pull request is in `pull`. `a` implements
and passed at head-a1, and no read of that head and no run of `a` stands in this generation, so the settle's last pass
returns it (`unreadable`, `returnLacking`). The current join prevents the stale-join rule from masking the waiting-guard
fault during the repeated settle.

The plant, `guardSettle`, is the current settle pass with the old on-main guard restored only on the waiting rejoin;
`guardStep` is the whole `Settle` with it.

- `refutes_guard`: `RejoinsWaitingOnMain` refuses it: at `waitState PullRequestMerged` the waiting rejoin takes `m`,
  and the plant moves `m` on.
- `plant_stalls`: the plant passes `m` at its passed head "", and the same `Settle` returns `a`; the next `Settle` with
  the plant rejoins `m` neither, since `a` runs, so at each fact's close `m` stands passed at "", a head no finish takes
  (`finishAttested` needs a joined head of a task's pass), and an attester that reads `m` waits for nothing that will
  come.
- `controls`: the copy's pass rejoins `m` (running at its test, waiting for its join, pass 1, its join asked at attempt
  2, its merged work kept) and the whole `Settle` also returns `a`. With `m`'s own pull request open (not on main) the
  copy's pass and the plant agree, and both rejoin `m` as before. A task that implements something, waiting for its
  attestation with its own tester's row failed and its own pull request merged, is not taken by this rejoin: the copy's
  pass and the plant agree there, and neither rejoins it.
-/

namespace Workflow.Faults.OnMainWaitingPasses

open Workflow Workflow.SettleAttest Workflow.OnMainRejoin

/-! ## The plant -/

/-- The settle loop with the old on-main guard restored on the waiting rejoin. -/
def guardBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && !onMain t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield (reenterReview st ti)
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

/-- The settle pass with the planted waiting-rejoin guard. -/
def guardSettle (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (guardBody (finishAttested st).s))

/-- The ordinary settle repetition, with the planted pass. -/
def guardRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := guardSettle st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else guardRounds fuel next

def guardAttestations (st : Stepping) : Stepping := guardRounds (st.s.tasks.length + 1) st

/-- The whole `Settle` with the plant's settle of the attestations (`settle`, Step.lean). -/
def guardStep (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (guardAttestations st) none)))
  (st.s, st.effects)

/-! ## The states -/

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "test-m", attests := true, type := TypeTesting }
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl-a", implements := true,
                              type := TypeImplementation }

/-- `a`, passed again at head-a1: implements, passed, not done; no read of its head stands. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, pass := 1, passedHead := "head-a1",
    joinedHead := "head-a1", joinedInputs := [{ key := "head:a", head := "head-a1" }], pullState := PullRequestOpen,
    pullHead := "head-a1" }

/-- `m`: tests `a`, never passed (passed head ""), waits for its attestation after its fail of `a` at head-a1, its join
holding `a` at head-a1, its own pull request in `pull`. -/
def mTask (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
    joinedHead := "head-m", joinedInputs := [{ key := "a", head := "head-a1" }], joinAttempt := 1, pullState := pull,
    pullHead := "head-m" }

/-- `m`'s failed row at its test. -/
def mRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Tester, claim := "test-m", completed := 50, verdict := VerdictFail,
    report := "test-m-report" }

/-- `m`'s fail of `a` at head-a1. -/
def mFailsA : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "m", position := 1, entry := 1, sourceHead := "head-a1", readHead := "head-m",
    verdict := VerdictFail, report := "test-m-report" }

/-- The state at the settle after `a`'s pass at head-a1, `m`'s own pull request in `pull`. Only `m` has a run in this
generation. -/
def waitState (pull : String) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 2, owner := "LEG-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, tasks := [aTask, mTask pull], evidence := [mFailsA], rows := [mRow],
    runs := [{ (default : Run) with task := "m", place := 1, role := Tester, claim := "test-m", entry := 1, given := true }] }

def waitB (pull : String) : Stepping := { s := waitState pull, effects := [], «at» := 300 }

/-- `x` implements and then tests itself: at its test, waiting for its attestation, its own tester's row failed, its own
pull request merged to main. -/
def xTask : Task :=
  { (default : Task) with
    id := "x", line := [{ implStep with claim := "impl-x" }, { testStep with claim := "test-x" }], «at» := 2,
    state := TaskRunning, wait := WaitAttestation, passedHead := "head-x", joinedHead := "head-x",
    joinedInputs := [{ key := "head:x", head := "head-x" }], pullState := PullRequestMerged, pullHead := "head-x" }

def implState : State :=
  { (default : State) with
    issue := "LEG-8", tree := "LEG-1", generation := 2, owner := "LEG-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, tasks := [xTask],
    rows := [{ (default : Row) with task := "x", place := 2, role := Tester, claim := "test-x", completed := 50,
                                    verdict := VerdictFail, report := "test-x-report" }],
    runs := [{ (default : Run) with task := "x", place := 2, role := Tester, claim := "test-x", entry := 1, given := true }] }

def implB : Stepping := { s := implState, effects := [], «at» := 300 }

/-! ## The facts, the controls and the refutation -/

/-- The waiting-rejoin fault is not masked by a stale join during the repeated pass. -/
theorem current_join_control :
    joinedCurrent (waitB PullRequestMerged).s.tasks ((waitB PullRequestMerged).s.tasks.getD 1 default) = true ∧
    (rowAt (waitB PullRequestMerged).s.rows "m" 1 Tester).verdict = VerdictFail ∧
    joinedCurrent (guardSettle (waitB PullRequestMerged)).s.tasks
      ((guardSettle (waitB PullRequestMerged)).s.tasks.getD 1 default) = true := by
  decide +kernel

/-- At `waitState PullRequestMerged`: `m` is on main, implements nothing, and the waiting rejoin takes it. -/
theorem facts :
    ((waitB PullRequestMerged).s.tasks.map (·.id)).Nodup ∧ (waitB PullRequestMerged).s.attests = true ∧
      (waitB PullRequestMerged).s.lingers = false ∧
      onMain ((waitB PullRequestMerged).s.tasks.getD 1 default) = true ∧
      RejoinsWaiting (waitB PullRequestMerged).s ((waitB PullRequestMerged).s.tasks.getD 1 default) ∧
      (stepAt ((waitB PullRequestMerged).s.tasks.getD 1 default)
        (firstAttesting ((waitB PullRequestMerged).s.tasks.getD 1 default))).2 = true ∧
      Rows.Contract (waitState PullRequestMerged) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals first
    | (unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel)
    | decide +kernel

/-- **Controls.** The copy's pass rejoins `m` on main: running at its test, waiting for its join, at pass 1, its join
asked at attempt 2, its merged work kept; the whole `Settle` also returns `a` to its implementation (running at 1, pass
2). With `m`'s own pull request open, the copy's pass and the plant leave the same state and the same effects, and both
rejoin `m`. At `implState` the copy's pass and the plant leave the same state and the same effects, and `x`, which
implements, is not rejoined. -/
theorem controls :
    ((settlePass (waitB PullRequestMerged)).s.tasks.getD 1 default).state = TaskRunning ∧
      ((settlePass (waitB PullRequestMerged)).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((settlePass (waitB PullRequestMerged)).s.tasks.getD 1 default).pass = 1 ∧
      ((settlePass (waitB PullRequestMerged)).s.tasks.getD 1 default).joinAttempt = 2 ∧
      (settlePass (waitB PullRequestMerged)).effects.any (fun f => f.kind == EffectJoin &&
        f.join.task == "m" && f.join.attempt == 2) = true ∧
      KeepsMergedWork (mTask PullRequestMerged) ((settlePass (waitB PullRequestMerged)).s.tasks.getD 1 default) ∧
      ((step (waitState PullRequestMerged) (NewSettle 300)).1.tasks.getD 1 default).wait = WaitJoin ∧
      ((step (waitState PullRequestMerged) (NewSettle 300)).1.tasks.getD 1 default).pass = 1 ∧
      ((step (waitState PullRequestMerged) (NewSettle 300)).1.tasks.getD 0 default).state = TaskRunning ∧
      ((step (waitState PullRequestMerged) (NewSettle 300)).1.tasks.getD 0 default).pass = 2 ∧
      (guardSettle (waitB PullRequestOpen)).s = (settlePass (waitB PullRequestOpen)).s ∧
      (guardSettle (waitB PullRequestOpen)).effects = (settlePass (waitB PullRequestOpen)).effects ∧
      (settlePass (waitB PullRequestOpen)).s.tasks = [aTask, Rejoined (mTask PullRequestOpen)] ∧
      (guardSettle implB).s = (settlePass implB).s ∧
      (guardSettle implB).effects = (settlePass implB).effects ∧
      ((settlePass implB).s.tasks.getD 0 default).wait ≠ WaitJoin ∧
      ((settlePass implB).s.tasks.getD 0 default).pass = 0 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The plant's settle leaves `m` passed, at passed head "". -/
theorem guard_passes :
    ((guardSettle (waitB PullRequestMerged)).s.tasks.getD 1 default).state = TaskPassed ∧
      ((guardSettle (waitB PullRequestMerged)).s.tasks.getD 1 default).passedHead = "" := by
  decide +kernel

/-- **The stall.** The whole `Settle` with the plant passes `m` at passed head "" and returns `a` (running at its
implementation, pass 2); the next `Settle` with the plant leaves `m` passed at "", rejoined by neither rejoin. -/
theorem plant_stalls :
    ((guardStep (waitState PullRequestMerged) 300).1.tasks.getD 1 default).state = TaskPassed ∧
      ((guardStep (waitState PullRequestMerged) 300).1.tasks.getD 1 default).passedHead = "" ∧
      ((guardStep (waitState PullRequestMerged) 300).1.tasks.getD 0 default).state = TaskRunning ∧
      ((guardStep (waitState PullRequestMerged) 300).1.tasks.getD 0 default).pass = 2 ∧
      ((guardStep (guardStep (waitState PullRequestMerged) 300).1 400).1.tasks.getD 1 default).state = TaskPassed ∧
      ((guardStep (guardStep (waitState PullRequestMerged) 300).1 400).1.tasks.getD 1 default).passedHead = "" ∧
      ((guardStep (guardStep (waitState PullRequestMerged) 300).1 400).1.tasks.getD 1 default).pass = 0 := by
  decide +kernel

/-- `rejoins_waiting_on_main` refuses the plant: `m` is on main, the waiting rejoin takes it, and the plant leaves it
passed. -/
theorem refutes_guard : ¬ RejoinsWaitingOnMain guardSettle := by
  intro h
  obtain ⟨hN, ha, hl, hm, hR, hok, -⟩ := facts
  have hs := (h (waitB PullRequestMerged) hN ha hl 1 (by decide) hm hR hok).2.2.2.2.2.2.1
  rw [guard_passes.1] at hs
  exact absurd hs (by decide)

/--
info: 'Workflow.Faults.OnMainWaitingPasses.current_join_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms current_join_control
/-- info: 'Workflow.Faults.OnMainWaitingPasses.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.OnMainWaitingPasses.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.OnMainWaitingPasses.guard_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms guard_passes
/--
info: 'Workflow.Faults.OnMainWaitingPasses.plant_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_stalls
/--
info: 'Workflow.Faults.OnMainWaitingPasses.refutes_guard' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_guard

end Workflow.Faults.OnMainWaitingPasses
