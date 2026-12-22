import Cores.Workflow.OnMainRejoin

/-!
# OnMainStaleJoinSkips: the stale-join rejoin that skips an attester whose own work is on main

LEGION's decision of 2026-12-18 20:16Z (`OnMainRejoin.lean`): the settle's stale-join rejoin takes an attester whose own
work is on main, as main's engine does (`workflow/attestation.go:672-677` at 689380f4). ClassifyB's state
(`TestAnAttesterWhoseOwnPullRequestMergedIsJoinedAgainWhenItsInputPassesAgain`,
origin/infra-6532/classify-reach-tests 4fe0f349, at the settle after `a`'s pass at head-a1): `a` implements and passed
again at head-a1, not done, never attested at that head; `b` tests `a`, passed at pass 0, its join holding `a` at head-a
and its evidence a pass of `a` at head-a, its own pull request merged to main.

Two plants of the settle of the attestations, each refuted by `RejoinsOnMain` (`OnMainRejoin.rejoins_on_main`):

- `skipSettle`: today's copy, whose stale-join rejoin skips a task on main (`!onMain t`, first-start-guard 225183f7).
  It leaves `b` passed at pass 0 with its pass of `a` at head-a, so `a` is never attested (`refutes_skip`).
- `fieldsSettle`: the copy's settle, but where it rejoins `b` the rejoin also changes the five fields it keeps: id, its
  own pull request's state and merge into the issue's base, `passedHeadOnMain` and the passed head (`refutes_fields`).

`controls`: at ClassifyB's state the copy's settle rejoins `b`: running at its test, waiting for its join, at pass 1, its
join asked at attempt 2, its merged work kept; so does the whole `Settle` event. Today's settle differs from the copy's
only in the skip: it leaves the tasks as they were, and its effects are the copy's without the join (both ask the read
of `a`'s head the finish queues). The field plant changes each of the five fields.
-/

namespace Workflow.Faults.OnMainStaleJoinSkips

open Workflow Workflow.SettleAttest Workflow.OnMainRejoin

/-! ## The plants -/

/-- The body of `settlePass`'s loop with a stale-join rejoin that skips a task on main (the planted fault;
first-start-guard 225183f7, the same at 9864f5a7 but for the skip); the rest is the copy's at c2101c3a. -/
def bodySkip (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && !onMain t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
      return .yield (rejoinAttester st ti true)
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  if step.phase == Merging && !t.reruns.isEmpty then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  let pull := if ran then entry.pullRequest else t.pullNumber
  let approvedHead :=
    if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
    else ""
  return .yield (moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                            head := row.commit, verdict := row.verdict, summary := row.summary,
                                            body := row.report } ended worked approvedHead pull)

/-- Today's settle of the attestations (first-start-guard 225183f7). -/
def skipSettle (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (bodySkip (finishAttested st).s))

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "test-b", attests := true, type := TypeTesting }
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl-a", implements := true,
                              type := TypeImplementation }

/-- `a` after its pass at head-a1: implements, passed, not done, its own head read. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, pass := 1, passedHead := "head-a1",
    joinedHead := "head-a1", joinedInputs := [{ key := "head:a", head := "head-a1" }], pullState := PullRequestOpen,
    pullHead := "head-a1" }

/-- `b`: tests `a`, passed at pass 0, its join holding `a` at head-a, its own pull request merged to main. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "head-b",
    joinedHead := "head-b", joinedInputs := [{ key := "a", head := "head-a" }], joinAttempt := 1,
    pullState := PullRequestMerged, pullHead := "head-b" }

/-- `b`'s pass of `a` at head-a, read at head-b (the Go test's seeded attestation). -/
def bPassA : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "b", position := 1, entry := 1, sourceHead := "head-a", readHead := "head-b",
    verdict := VerdictPass, report := "test-b-report" }

/-- ClassifyB's state at the settle after `a`'s pass at head-a1. -/
def classState : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, tasks := [aTask, bTask], evidence := [bPassA],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "impl-a", entry := 2, given := true },
             { (default : Run) with task := "b", place := 1, role := Tester, claim := "test-b", entry := 1, given := true }] }

def classB : Stepping := { s := classState, effects := [], «at» := 300 }

/-- `b` with the five fields the rejoin keeps changed. -/
def changed (T : Task) : Task :=
  { T with id := "b2", pullState := PullRequestOpen, pullMergedIntoIssueBase := true, passedHeadOnMain := true,
           passedHead := "" }

/-- The copy's settle, but where it rejoins `b` at ClassifyB's state the rejoin changes the five fields. -/
def fieldsSettle (st : Stepping) : Stepping :=
  if st.s = classState then
    let o := settleAttestations st
    { o with s.tasks := o.s.tasks.set 1 (changed (o.s.tasks.getD 1 default)) }
  else settleAttestations st

/-! ## The controls and the refutations -/

/-- ClassifyB's state: `b` is on main, the stale-join rejoin takes it, and `a` is not attested. -/
theorem facts :
    (classB.s.tasks.map (·.id)).Nodup ∧ classB.s.attests = true ∧ classB.s.lingers = false ∧
      onMain (classB.s.tasks.getD 1 default) = true ∧ RejoinsIdle classB.s (classB.s.tasks.getD 1 default) ∧
      (stepAt (classB.s.tasks.getD 1 default) (firstAttesting (classB.s.tasks.getD 1 default))).2 = true ∧
      taskAttested classState "a" = false ∧ Rows.Contract classState := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals first
    | (unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel)
    | decide +kernel

/-- **Controls.** The copy's settle rejoins `b`: running at its test, waiting for its join, at pass 1, its join asked at
attempt 2, its merged work kept; the whole `Settle` event does too. Today's settle differs from the copy's only in the
skip: it leaves the tasks as they were, the copy's tasks are those with `b` rejoined, and the copy's effects are
today's with the join added (both ask the read of `a`'s head that the finish queues). The field plant changes each of
the five fields of the rejoined `b`. -/
theorem controls :
    ((settleAttestations classB).s.tasks.getD 1 default).state = TaskRunning ∧
      ((settleAttestations classB).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((settleAttestations classB).s.tasks.getD 1 default).pass = 1 ∧
      ((settleAttestations classB).s.tasks.getD 1 default).joinAttempt = 2 ∧
      (settleAttestations classB).effects.any (fun f => f.kind == EffectJoin && f.join.task == "b" &&
        f.join.attempt == 2) = true ∧
      KeepsMergedWork bTask ((settleAttestations classB).s.tasks.getD 1 default) ∧
      ((step classState (NewSettle 300)).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step classState (NewSettle 300)).1.tasks.getD 1 default).wait = WaitJoin ∧
      ((step classState (NewSettle 300)).1.tasks.getD 1 default).pass = 1 ∧
      (skipSettle classB).s.tasks = classState.tasks ∧
      (settleAttestations classB).s.tasks = [aTask, Rejoined bTask] ∧
      (skipSettle classB).effects = (finishAttested classB).effects ∧
      (settleAttestations classB).effects.map (·.kind) = (skipSettle classB).effects.map (·.kind) ++ [EffectJoin] ∧
      ((fieldsSettle classB).s.tasks.getD 1 default).id ≠ bTask.id ∧
      ((fieldsSettle classB).s.tasks.getD 1 default).pullState ≠ bTask.pullState ∧
      ((fieldsSettle classB).s.tasks.getD 1 default).pullMergedIntoIssueBase ≠ bTask.pullMergedIntoIssueBase ∧
      ((fieldsSettle classB).s.tasks.getD 1 default).passedHeadOnMain ≠ bTask.passedHeadOnMain ∧
      ((fieldsSettle classB).s.tasks.getD 1 default).passedHead ≠ bTask.passedHead := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Today's settle leaves `b` passed. -/
theorem skip_leaves : ((skipSettle classB).s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

/-- The field plant's `b` has another id. -/
theorem fields_id : ((fieldsSettle classB).s.tasks.getD 1 default).id ≠ bTask.id := by
  decide +kernel

/-- `rejoins_on_main` refuses today's settle: `b` is on main, the stale-join rejoin takes it, and today's settle leaves
it passed. -/
theorem refutes_skip : ¬ RejoinsOnMain skipSettle := by
  intro h
  obtain ⟨hN, ha, hl, hm, hR, hok, -, -⟩ := facts
  have hs := (h classB hN ha hl 1 (by decide) hm hR hok (by decide +kernel)).2.2.2.2.2.2.1
  rw [skip_leaves] at hs
  exact absurd hs (by decide)

/-- `rejoins_on_main` refuses the field plant: its rejoin of `b` changes `b`'s id (and each other field it keeps,
`controls`). -/
theorem refutes_fields : ¬ RejoinsOnMain fieldsSettle := by
  intro h
  obtain ⟨hN, ha, hl, hm, hR, hok, -, -⟩ := facts
  have hid := (h classB hN ha hl 1 (by decide) hm hR hok (by decide +kernel)).1
  exact fields_id hid

/-- info: 'Workflow.Faults.OnMainStaleJoinSkips.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.OnMainStaleJoinSkips.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.OnMainStaleJoinSkips.skip_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms skip_leaves
/-- info: 'Workflow.Faults.OnMainStaleJoinSkips.fields_id' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fields_id
/--
info: 'Workflow.Faults.OnMainStaleJoinSkips.refutes_skip' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_skip
/--
info: 'Workflow.Faults.OnMainStaleJoinSkips.refutes_fields' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_fields

end Workflow.Faults.OnMainStaleJoinSkips
