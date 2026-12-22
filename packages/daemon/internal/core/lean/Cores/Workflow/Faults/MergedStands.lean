import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules
import Cores.Workflow.SettleAttest

/-!
# MergedStands: today's moves of a task whose own pull request merged to main

LEGION's rule of 2026-12-17 22:52Z (INFRA-3570): no step changes a task whose own pull request merged to main, except
to close it. Two moves of the copy at `origin/infra-6532/s2-on-cutover` 324e7d84 broke it (MergedNeverBack's sites):

- Site 1: the settle of the attestations rejoined a task that implements nothing, passed, whose join went stale, also
  where its own pull request had merged to main (`settleOld`, the copy's loop at 324e7d84). LEGION's decision of
  2026-12-18 20:16Z made that rejoin the rule, as main's engine has it (`workflow/attestation.go:672-677` at 689380f4):
  it runs the attesting step again and sends none of the task's merged work back (`OnMainRejoin.lean`,
  `MergedNeverBack.lean`). Site 1 is now a control of that rule: the copy's settle and `settleOld` agree at the merged
  task (`site1_control`); `Faults/OnMainStaleJoinSkips.lean` plants the skip the decision removed.
- Site 5: the plant uses the running task's move into its retro hold to model a move at a passed task's merged pull
  request (`movesMerged`). The current own-pull-request event releases only a running task (`44b5514a`); the passed
  input does not move. `pull_request_event_rule` (`PullRequestEventRule`) refuses the plant.

`controls` shows the copy rejoins the merged task `i` as it does the open one, and leaves merged `b` as it was.
-/

namespace Workflow.Faults.MergedStands

open Workflow SettleAttest

/-! ## Site 1 -/

/-- The copy's settle loop body at 324e7d84: no task's own pull request read. It carries the first-start guard
(`t.«at» != 0`, LEGION's decision with CHECK of 2026-12-18 15:28Z) as the copy does, so it differs from the copy only in
the own pull request's reading. -/
def bodyOld (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

/-- The copy's `settleAttestations` at 324e7d84. -/
def settleOld (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (bodyOld (finishAttested st).s))

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, type := TypeTesting }
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true,
                              type := TypeImplementation }

/-- Input `a` passed again at `a2`; integration task `i` passed at `i1`, its join holding `a1`, its own pull request in
`pull`. -/
def staleJoin (pull : String) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
      tasks := [
        { (default : Task) with
          id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a2", joinedHead := "a2",
          joinedInputs := [{ key := "head:a", head := "a2" }], pullState := PullRequestOpen, pullHead := "a2" },
        { (default : Task) with
          id := "i", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "i1",
          joinedHead := "i1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1, pullState := pull,
          pullHead := "i1" }],
      runs := [
        { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
        { (default : Run) with task := "i", place := 1, role := Tester, claim := "t", entry := 1, given := true }] },
    effects := [], «at» := 300 }

/-! ## Site 5 -/

def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }

/-- Task `b` passed at its implementation, before its retro, its own pull request in `pull`; the issue holds an open
child, so the retro is held. -/
def passedBefore (pull : String) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "b1", repo := "o/r", number := 12, task := "b", mergeState := "clean" },
    openChildren := [{ key := "LEG-9", status := "todo", cycle := "" }],
    tasks := [
      { (default : Task) with
        id := "b", line := [implStep, retroStep], «at» := 1, state := TaskPassed, passedHead := "b1",
        joinedHead := "b1", pullState := pull, pullHead := "b1" }],
    runs := [
      { (default : Run) with task := "b", place := 1, role := Implementer, claim := "i", entry := 1, given := true }],
    rows := [
      { (default : Row) with task := "b", place := 1, role := Implementer, claim := "i", commit := "b1", completed := 50 }] }

def prEvent : Event :=
  NewPullRequest 200 { task := "b", pullRequest := (passedBefore PullRequestMerged).pullRequest, own := true, tells := false }

/-- `s` with task `b`'s own pull request merged. -/
def markMerged (s : State) : State :=
  { s with tasks := s.tasks.map fun u => if u.id == "b" then { u with pullState := PullRequestMerged } else u }

/-- The running-task release supplies the effects of the planted move. -/
def todayOut : State × List Effect :=
  let s := passedBefore ""
  let running := { s with tasks := s.tasks.map fun (t : Task) => { t with state := TaskRunning } }
  let o := step running prEvent
  (markMerged o.1, o.2)

def todayPassedOut : State × List Effect :=
  step (passedBefore "") prEvent

/-- The running-task gate refuses the same release when the implementation is already passed (`44b5514a`). -/
theorem today_passed_control :
    todayPassedOut.2 = [] ∧ (todayPassedOut.1.tasks.map (·.state)) = [TaskPassed] := by
  decide +kernel

def movesMerged (s : State) (e : Event) : State × List Effect :=
  if s = passedBefore PullRequestMerged ∧ e = prEvent then todayOut else step s e

/-! ## The controls and the refutations -/

/-- The copy rejoins the task `i` whose join went stale, its own pull request merged or open, as `settleOld` does. The
copy's pull request event leaves merged `b` passed with no effect; the running fixture moves with three. -/
theorem controls :
    ((settleAttestations (staleJoin PullRequestMerged)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    ((settleOld (staleJoin PullRequestMerged)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    ((settleAttestations (staleJoin PullRequestOpen)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    (step (passedBefore PullRequestMerged) prEvent).2 = [] ∧
    ((step (passedBefore PullRequestMerged) prEvent).1.tasks.map (·.state)) = [TaskPassed] ∧
    todayOut.2.length = 3 ∧ (todayOut.1.tasks.map (·.state)) = [TaskHeldForChildren] := by
  decide +kernel

/-- Site 1, a control of LEGION's 2026-12-18 20:16Z rule: at the merged task whose join went stale, the copy's settle
and `settleOld` leave the same state and the same effects. -/
theorem site1_control :
    (settleOld (staleJoin PullRequestMerged)).s = (settleAttestations (staleJoin PullRequestMerged)).s ∧
      (settleOld (staleJoin PullRequestMerged)).effects = (settleAttestations (staleJoin PullRequestMerged)).effects := by
  decide +kernel

/-- Site 5: the rule gives no effect at a merged passed task's own pull request event, unlike the planted move. -/
theorem refutes_pull_request : ¬ PullRequestEventRule movesMerged := by
  intro h
  have hng : PullRequestRules.NamesNoGroup (passedBefore PullRequestMerged) prEvent.pullRequest :=
    PullRequestRules.namesNoGroup_of_no_joins (by decide +kernel)
  have h1 := h (passedBefore PullRequestMerged) prEvent rfl hng
  have h2 := pull_request_event_rule (passedBefore PullRequestMerged) prEvent rfl hng
  have hp : movesMerged (passedBefore PullRequestMerged) prEvent = todayOut := by
    simp only [movesMerged, and_self, ↓reduceIte]
  rw [hp, ← h2] at h1
  have := congrArg (fun o : State × List Effect => o.2.length) h1
  simp only [controls.2.2.2.1, controls.2.2.2.2.2.1, List.length_nil] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.MergedStands.today_passed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_passed_control
/-- info: 'Workflow.Faults.MergedStands.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MergedStands.site1_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms site1_control
/-- info: 'Workflow.Faults.MergedStands.refutes_pull_request' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_pull_request

end Workflow.Faults.MergedStands
