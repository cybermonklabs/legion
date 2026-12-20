import Cores.Workflow.HeldCompletion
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
- Site 5: the task's own pull request event moved a passed task that stands before its line's end, its own pull request
  not merged to main, into its retro hold, so it lost its pass. After LEGION's rule of 22:52Z the copy held such a task
  only where its work was on main (a98398f3's guard, `onMain t && stepsPassed t`). A passed task holds no completion,
  on main or not (the review of cybermonklabs/legion#11055, F1 and D1), so the copy now holds every passed task
  (`HeldCompletion.PassedHolds`). `pullRequestOld` is a98398f3's `pullRequestEvent`, the copy's but for that guard and
  the `!stepsPassed t` that guarded the end of a hold; `stepOld` is the copy's step with it. Three of its answers to a
  passed task not on main are refuted: at its own pull request open at the passed head it moves the task into its retro
  hold (`refutes_pull_request`, `refutes_open`); synchronized to another head and told, it tells the owner the task
  stays in implementing (`refutes_told`, the review's red case); merged into another issue's branch at the passed head
  (LEGION's E1 raises the merge in every phase) it moves the task on again (`refutes_merged_into_issue`).

`controls` shows the copy rejoins the merged task `i` as it does the open one; at site 5 the copy moves and tells
nothing on each of the three events, `stepOld` agrees with the copy where the passed task is on main and where the task
still runs its step (which the event moves into its retro hold), and a passed task whose last step is a reviewer's is
held by both, its standing read (reviewing) before any guard.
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
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" }

/-- Task `b`'s own pull request #12 on `o/r`, in `state` at `head`, merged into another issue's branch where
`intoIssue`. -/
def pullB (state head : String) (intoIssue : Bool) : PullRequest :=
  { (default : PullRequest) with
    state, head, repo := "o/r", number := 12, task := "b", mergeState := "clean", mergedIntoIssueBase := intoIssue }

/-- Task `b` passed at its last step, `line`'s place `place`, its implementer's row holding `b1`, as the loader reads
it at the event of `pr`: the record holds `pr` and `b`'s own pull request is `pr`. The issue holds an open child, so a
retro is held. -/
def passedAt (pr : PullRequest) (line : List LineStep) (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100,
    pullRequest := pr,
    openChildren := [{ key := "LEG-9", status := "todo", cycle := "" }],
    tasks := [
      { (default : Task) with
        id := "b", line, «at» := place, state := TaskPassed, passedHead := "b1", joinedHead := "b1",
        pullState := pr.state, pullHead := pr.head, pullMergedIntoIssueBase := pr.mergedIntoIssueBase }],
    runs := [
      { (default : Run) with task := "b", place := 1, role := Implementer, claim := "i", entry := 1, given := true }],
    rows := [
      { (default : Row) with task := "b", place := 1, role := Implementer, claim := "i", commit := "b1", completed := 50 }] }

/-- Task `b` passed at its implementation, before its retro. -/
def passedBefore (pr : PullRequest) : State := passedAt pr [implStep, retroStep] 1

/-- The same task still running its implementation step. -/
def runningBefore (pr : PullRequest) : State :=
  { passedBefore pr with tasks := (passedBefore pr).tasks.map fun u => { u with state := TaskRunning } }

/-- Task `b`'s own pull request event of `pr`: the pull request the state holds (INFRA-6532's slice S1). -/
def prEvent (pr : PullRequest) (tells : Bool) : Event := NewPullRequest 200 { task := "b", pullRequest := pr, tells }

/-- Open at the passed head; synchronized to another head and told; merged into another issue's branch at the passed
head; merged to main at the passed head. -/
def openAtHead : PullRequest := pullB PullRequestOpen "b1" false
def openElsewhere : PullRequest := pullB PullRequestOpen "b2" false
def mergedIntoIssue : PullRequest := pullB PullRequestMerged "b1" true
def mergedToMainPr : PullRequest := pullB PullRequestMerged "b1" false

/-- a98398f3's `pullRequestEvent`: the copy's but for its guard, which held a passed task only where its work was on
main, and the end of a hold, which it guarded by `!stepsPassed t`. -/
def pullRequestOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The copy's step with a98398f3's `pullRequestEvent`. -/
def stepOld (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then pullRequestOld s e.«at» e.pullRequest else step s e

/-! ## The controls and the refutations -/

/-- The copy rejoins the task `i` whose join went stale, its own pull request merged or open, as `settleOld` does. At
site 5 the copy moves and tells nothing at the passed task `b`, not on main, on its own pull request open at the
passed head, synchronized to another head and told, or merged into another issue's branch at the passed head; it moves
`b` still running its step into its retro hold (two notices and the end of its step), as `stepOld` does; `stepOld`
holds `b` where it is on main, as the copy does; and a passed task whose last step is a reviewer's is held by both. -/
theorem controls :
    ((settleAttestations (staleJoin PullRequestMerged)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    ((settleOld (staleJoin PullRequestMerged)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    ((settleAttestations (staleJoin PullRequestOpen)).s.tasks.map (·.joinAttempt)) = [0, 2] ∧
    step (passedBefore openAtHead) (prEvent openAtHead false) =
      (PullRequestRules.recorded (passedBefore openAtHead) (prEvent openAtHead false).pullRequest, []) ∧
    step (passedBefore openElsewhere) (prEvent openElsewhere true) =
      (PullRequestRules.recorded (passedBefore openElsewhere) (prEvent openElsewhere true).pullRequest, []) ∧
    step (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false) =
      (PullRequestRules.recorded (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false).pullRequest, []) ∧
    (step (runningBefore openAtHead) (prEvent openAtHead false)).2.map (·.kind) =
      [EffectNotice, EffectNotice, EffectEndStep] ∧
    ((step (runningBefore openAtHead) (prEvent openAtHead false)).1.tasks.map (·.state)) = [TaskHeldForChildren] ∧
    stepOld (runningBefore openAtHead) (prEvent openAtHead false) =
      step (runningBefore openAtHead) (prEvent openAtHead false) ∧
    stepOld (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) =
      (PullRequestRules.recorded (passedBefore mergedToMainPr) (prEvent mergedToMainPr false).pullRequest, []) ∧
    step (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) =
      (PullRequestRules.recorded (passedBefore mergedToMainPr) (prEvent mergedToMainPr false).pullRequest, []) ∧
    step (passedAt openElsewhere [implStep, reviewStep] 2) (prEvent openElsewhere true) =
      (PullRequestRules.recorded (passedAt openElsewhere [implStep, reviewStep] 2)
        (prEvent openElsewhere true).pullRequest, []) ∧
    stepOld (passedAt openElsewhere [implStep, reviewStep] 2) (prEvent openElsewhere true) =
      step (passedAt openElsewhere [implStep, reviewStep] 2) (prEvent openElsewhere true) ∧
    step (passedAt mergedIntoIssue [implStep, reviewStep] 2) (prEvent mergedIntoIssue false) =
      (PullRequestRules.recorded (passedAt mergedIntoIssue [implStep, reviewStep] 2)
        (prEvent mergedIntoIssue false).pullRequest, []) := by
  decide +kernel

/-- Site 1, a control of LEGION's 2026-12-18 20:16Z rule: at the merged task whose join went stale, the copy's settle
and `settleOld` leave the same state and the same effects. -/
theorem site1_control :
    (settleOld (staleJoin PullRequestMerged)).s = (settleAttestations (staleJoin PullRequestMerged)).s ∧
      (settleOld (staleJoin PullRequestMerged)).effects = (settleAttestations (staleJoin PullRequestMerged)).effects := by
  decide +kernel

/-- The facts the site 5 refutations read, at a passed task `b` not on main and its own pull request `pr`: the event is
own and names `b`, at index 0, whose steps passed; and `stepOld`'s answer is not the pull request recorded and nothing
more. -/
def Site5 (pr : PullRequest) (tells : Bool) : Prop :=
  PullRequestRules.Own (passedBefore pr) (prEvent pr tells).pullRequest ∧
    PullRequestRules.namedTask (passedBefore pr) (prEvent pr tells).pullRequest = some 0 ∧
    stepsPassed ((passedBefore pr).tasks.getD 0 default) = true ∧
    onMain ((passedBefore pr).tasks.getD 0 default) = false ∧
    stepOld (passedBefore pr) (prEvent pr tells) ≠
      (PullRequestRules.recorded (passedBefore pr) (prEvent pr tells).pullRequest, [])

instance (pr : PullRequest) (tells : Bool) : Decidable (Site5 pr tells) := by unfold Site5; infer_instance

/-- What `stepOld` does there: open at the passed head, it moves `b` into its retro hold (two notices and the end of
its step); synchronized to another head and told, it tells the owner the pull request is missing, so `b` "stays in
implementing"; merged into another issue's branch at the passed head, it moves `b` on again. -/
theorem site5_facts :
    Site5 openAtHead false ∧ Site5 openElsewhere true ∧ Site5 mergedIntoIssue false ∧
    (stepOld (passedBefore openAtHead) (prEvent openAtHead false)).2.map (·.kind) =
      [EffectNotice, EffectNotice, EffectEndStep] ∧
    ((stepOld (passedBefore openAtHead) (prEvent openAtHead false)).1.tasks.map (·.state)) = [TaskHeldForChildren] ∧
    (stepOld (passedBefore openElsewhere) (prEvent openElsewhere true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (stepOld (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false)).2.any (·.kind == EffectEndStep) = true := by
  decide +kernel

/-- A plant whose site 5 facts hold at `pr` holds no passed task there. -/
theorem refutes_of {pr : PullRequest} {tells : Bool} (hf : Site5 pr tells) : ¬ HeldCompletion.PassedHolds stepOld := by
  intro h
  obtain ⟨ho, hn, hp, -, hne⟩ := hf
  exact hne (h (passedBefore pr) 200 (prEvent pr tells).pullRequest 0 ho hn hp)

/-- Open at the passed head, `stepOld` moves the passed task. -/
theorem refutes_open : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.1

/-- Synchronized to another head and told, `stepOld` tells the owner a passed task stays in implementing (the review's
red case). -/
theorem refutes_told : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.1

/-- Merged into another issue's branch at the passed head, `stepOld` moves the passed task on again. -/
theorem refutes_merged_into_issue : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.2.1

/-- Site 5: the rule gives the recorded pull request and no effect at a passed task's own pull request event; `stepOld`
moves it. -/
theorem refutes_pull_request : ¬ PullRequestEventRule stepOld := by
  intro h
  obtain ⟨ho, hn, hp, -, hne⟩ := site5_facts.1
  have h1 := h (passedBefore openAtHead) (prEvent openAtHead false) rfl
  rw [← pull_request_event_rule (passedBefore openAtHead) (prEvent openAtHead false) rfl] at h1
  exact hne (h1.trans (HeldCompletion.passed_holds _ 200 _ 0 ho hn hp))

/-- info: 'Workflow.Faults.MergedStands.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MergedStands.site1_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms site1_control
/-- info: 'Workflow.Faults.MergedStands.refutes_pull_request' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_pull_request
/-- info: 'Workflow.Faults.MergedStands.site5_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms site5_facts
/-- info: 'Workflow.Faults.MergedStands.refutes_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_open
/-- info: 'Workflow.Faults.MergedStands.refutes_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_told
/--
info: 'Workflow.Faults.MergedStands.refutes_merged_into_issue' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_merged_into_issue

end Workflow.Faults.MergedStands
