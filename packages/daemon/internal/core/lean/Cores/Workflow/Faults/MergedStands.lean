import Cores.Workflow.HeldCompletion
import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules
import Cores.Workflow.SettleAttest

/-!
# MergedStands: the moves of a passed or merged task that its own events must not make

LEGION's rule of 2026-12-17 22:52Z (INFRA-3570): no step changes a task whose own pull request merged to main, except
to close it. Two moves of the copy at `origin/infra-6532/s2-on-cutover` 324e7d84 broke it (MergedNeverBack's sites):

- Site 1: the settle of the attestations rejoined a task that implements nothing, passed, whose join went stale, also
  where its own pull request had merged to main (`settleOld`, the copy's loop at 324e7d84). LEGION's decision of
  2026-12-18 20:16Z made that rejoin the rule, as main's engine has it (`workflow/attestation.go:672-677` at 689380f4):
  it runs the attesting step again and sends none of the task's merged work back (`OnMainRejoin.lean`,
  `MergedNeverBack.lean`). Site 1 is now a control of that rule: the copy's settle and `settleOld` agree at the merged
  task (`site1_control`); `Faults/OnMainStaleJoinSkips.lean` plants the skip the decision removed.
- Site 5: the task's own pull request event moved a passed task, standing at its implementation step before its retro,
  into its retro hold, so it lost its pass. The rule of 22:52Z held such a task where its work was on main (the guard
  `onMain(t) && stepsPassed(t)` of Go's `pullRequestEvent` in core/workflow's held.go on main); a passed task holds no
  completion, on main or not (the review of cybermonklabs/legion#11055, F1 and D1), so the copy's `pullRequestEvent`
  now holds every passed task (`PullRequestRules.Judged`, `HeldCompletion.PassedHolds`). `pullRequestGuarded held` is
  Go's `pullRequestEvent` on main, with the place of its on-main guard given to `held`, and `stepGuarded held` the
  copy's step with it: `stepOld` carries the on-main guard, `stepNoGuard` none. `stepNoGuard` moves the passed task
  whose own pull request merged to main at its passed head (`refutes_pull_request`, the move of 22:52Z). `stepOld`
  holds that task but not one whose work is not on main: at its own pull request open at the passed head it moves it
  into its retro hold (`refutes_open`); synchronized to another head and told, it tells the owner the task stays in
  implementing (`refutes_told`, the review's red case), and so for a passed task at its implementation step whose last
  step is a reviewer's (`site5_facts`); merged into another issue's branch at the passed head (LEGION's E1 raises the
  merge in every phase) it moves it on again (`refutes_merged_into_issue`).

`controls` shows the copy rejoins the merged task `i` as it does the open one; at site 5 the copy records the pull
request and changes nothing more on each of the five events, each of which a plant fails; both plants are the copy
where the task still runs its step (the event moves it into its retro hold); and `stepOld` holds the passed task on main,
which `stepNoGuard` moves.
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
  if step.phase == Merging && !t.reruns.isEmpty then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report, record := row.record } ended worked)

/-- The copy's `settleAttestations` over `bodyOld`. -/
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
<<<<<<< worktree
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" }

/-- Task `b`'s own pull request #12 on `o/r`, in `state` at `head`, merged into another issue's branch where
`intoIssue`. -/
def pullB (state head : String) (intoIssue : Bool) : PullRequest :=
  { (default : PullRequest) with
    state, head, repo := "o/r", number := 12, task := "b", mergeState := "clean", mergedIntoIssueBase := intoIssue }
||||||| base
=======
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" }
>>>>>>> main854

<<<<<<< worktree
/-- Task `b` passed at place `place` of `line`, its implementer's row holding `b1`, as the loader reads it at the event
of `pr`: the record holds `pr` and `b`'s own pull request is `pr`. The issue holds an open child, so a retro is held. -/
def passedAt (pr : PullRequest) (line : List LineStep) (place : Int64) : State :=
||||||| base
/-- Task `b` passed at its implementation, before its retro, its own pull request in `pull`; the issue holds an open
child, so the retro is held. -/
def passedBefore (pull : String) : State :=
=======
/-- Task `b`'s own pull request #12 on `o/r`, in `state` at `head`, merged into another issue's branch where
`intoIssue`. -/
def pullB (state head : String) (intoIssue : Bool) : PullRequest :=
  { (default : PullRequest) with
    state, head, repo := "o/r", number := 12, task := "b", mergeState := "clean", mergedIntoIssueBase := intoIssue }

/-- Task `b` passed at place `place` of `line`, its implementer's row holding `b1`, as the loader reads it at the event
of `pr`: the record holds `pr` and `b`'s own pull request is `pr`. The issue holds an open child, so a retro is held. -/
def passedAt (pr : PullRequest) (line : List LineStep) (place : Int64) : State :=
>>>>>>> main854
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

/-- Task `b` passed at its implementation, its last step a reviewer's. -/
def passedReviewLast (pr : PullRequest) : State := passedAt pr [implStep, reviewStep] 1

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

/-- Go's `pullRequestEvent` in core/workflow's held.go on main, with the place of its on-main guard given to `held`:
the copy's `pullRequestEvent` but for that guard, after the standing read, and the end of a hold, guarded by
`!stepsPassed t`. -/
def pullRequestGuarded (held : Task → Bool) (s : State) («at» : Core.Time) (p : PullRequestEvent) :
    State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if held t then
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
                                       body := row.report, record := row.record } ended worked (mainHead t pr)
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
                           verdict := row.verdict, summary := row.summary, body := row.report, record := row.record } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The copy's step with `pullRequestGuarded held`. -/
def stepGuarded (held : Task → Bool) (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then pullRequestGuarded held s e.«at» e.pullRequest else step s e

/-- The step with the on-main guard of Go's `pullRequestEvent` on main: a passed task held only where its work is on
main. -/
def stepOld : State → Event → State × List Effect := stepGuarded fun t => onMain t && stepsPassed t

/-- The step with no on-main guard: a passed task standing at its implementation step is held only from the end of a
hold (`!stepsPassed t`), so its own pull request's event at its passed head moves it. -/
def stepNoGuard : State → Event → State × List Effect := stepGuarded fun _ => false

/-! ## The controls and the refutations -/

/-- The copy rejoins the task `i` whose join went stale, its own pull request merged or open, as `settleOld` does. At
site 5 the copy records the pull request and changes nothing more at the passed task `b` on each of five events, each
of which a plant fails (`site5_facts`): its own pull request open at the passed head, synchronized to another head and
told, merged into another issue's branch at the passed head, merged to main at the passed head, and, with a reviewer's
last step, synchronized to another head and told. Both plants are the copy where `b` still runs its step, which the
event moves into its retro hold (two notices and the end of its step), and `stepOld` holds `b` on main. -/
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
    step (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) =
      (PullRequestRules.recorded (passedBefore mergedToMainPr) (prEvent mergedToMainPr false).pullRequest, []) ∧
    step (passedReviewLast openElsewhere) (prEvent openElsewhere true) =
      (PullRequestRules.recorded (passedReviewLast openElsewhere) (prEvent openElsewhere true).pullRequest, []) ∧
    (step (runningBefore openAtHead) (prEvent openAtHead false)).2.map (·.kind) =
      [EffectNotice, EffectNotice, EffectEndStep] ∧
    ((step (runningBefore openAtHead) (prEvent openAtHead false)).1.tasks.map (·.state)) = [TaskHeldForChildren] ∧
    stepOld (runningBefore openAtHead) (prEvent openAtHead false) =
      step (runningBefore openAtHead) (prEvent openAtHead false) ∧
    stepNoGuard (runningBefore openAtHead) (prEvent openAtHead false) =
      step (runningBefore openAtHead) (prEvent openAtHead false) ∧
    stepOld (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) =
      step (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) := by
  decide +kernel

/-- Site 1, a control of LEGION's 2026-12-18 20:16Z rule: at the merged task whose join went stale, the copy's settle
and `settleOld` leave the same state and the same effects. -/
theorem site1_control :
    (settleOld (staleJoin PullRequestMerged)).s = (settleAttestations (staleJoin PullRequestMerged)).s ∧
      (settleOld (staleJoin PullRequestMerged)).effects = (settleAttestations (staleJoin PullRequestMerged)).effects := by
  decide +kernel

<<<<<<< worktree
/-- The facts a site 5 refutation reads, for the plant `f` at a state `s` whose task `b` passed and its own pull
request `pr`: the event is own, no review, and names `b`, at index 0, which stands at implementing and whose steps
passed; and `f`'s answer is not the pull request recorded and nothing more. -/
def Site5 (f : State → Event → State × List Effect) (s : State) (pr : PullRequest) (tells : Bool) : Prop :=
  PullRequestRules.Own s (prEvent pr tells).pullRequest ∧ (prEvent pr tells).pullRequest.cause ≠ CauseReview ∧
    PullRequestRules.namedTask s (prEvent pr tells).pullRequest = some 0 ∧
    standing (s.tasks.getD 0 default) = Implementing ∧
    stepsPassed (s.tasks.getD 0 default) = true ∧
    f s (prEvent pr tells) ≠ (PullRequestRules.recorded s (prEvent pr tells).pullRequest, [])

instance (f : State → Event → State × List Effect) (s : State) (pr : PullRequest) (tells : Bool) :
    Decidable (Site5 f s pr tells) := by unfold Site5; infer_instance

/-- What the plants do. `stepOld`, at a passed `b` not on main: open at the passed head, it moves `b` into its retro
hold (two notices and the end of its step); synchronized to another head and told, it tells the owner the pull request
is missing, so `b` "stays in implementing", and so where `b`'s last step is a reviewer's; merged into another issue's
branch at the passed head, it moves `b` on again into its retro hold. `stepNoGuard`, at `b` on main, its own pull
request merged to main at the passed head, moves `b` into its retro hold. -/
theorem site5_facts :
    Site5 stepOld (passedBefore openAtHead) openAtHead false ∧
    Site5 stepOld (passedBefore openElsewhere) openElsewhere true ∧
    Site5 stepOld (passedBefore mergedIntoIssue) mergedIntoIssue false ∧
    Site5 stepOld (passedReviewLast openElsewhere) openElsewhere true ∧
    Site5 stepNoGuard (passedBefore mergedToMainPr) mergedToMainPr false ∧
    onMain ((passedBefore openAtHead).tasks.getD 0 default) = false ∧
    onMain ((passedBefore openElsewhere).tasks.getD 0 default) = false ∧
    onMain ((passedBefore mergedIntoIssue).tasks.getD 0 default) = false ∧
    onMain ((passedReviewLast openElsewhere).tasks.getD 0 default) = false ∧
    onMain ((passedBefore mergedToMainPr).tasks.getD 0 default) = true ∧
    (stepOld (passedBefore openAtHead) (prEvent openAtHead false)).2.map (·.kind) =
      [EffectNotice, EffectNotice, EffectEndStep] ∧
    ((stepOld (passedBefore openAtHead) (prEvent openAtHead false)).1.tasks.map (·.state)) = [TaskHeldForChildren] ∧
    (stepOld (passedBefore openElsewhere) (prEvent openElsewhere true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (stepOld (passedReviewLast openElsewhere) (prEvent openElsewhere true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (stepOld (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false)).2.any (·.kind == EffectEndStep) = true ∧
    ((stepOld (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false)).1.tasks.map (·.state)) =
      [TaskHeldForChildren] ∧
    ((stepNoGuard (passedBefore mergedToMainPr) (prEvent mergedToMainPr false)).1.tasks.map (·.state)) =
      [TaskHeldForChildren] := by
  decide +kernel

/-- A plant whose site 5 facts hold holds no passed task there. -/
theorem refutes_of {f : State → Event → State × List Effect} {s : State} {pr : PullRequest} {tells : Bool}
    (hf : Site5 f s pr tells) : ¬ HeldCompletion.PassedHolds f := by
  intro h
  obtain ⟨ho, hc, hn, hI, hp, hne⟩ := hf
  exact hne (h s 200 (prEvent pr tells).pullRequest 0 ho hc rfl hn hI hp)

/-- Open at the passed head, `stepOld` moves the passed task. -/
theorem refutes_open : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.1

/-- Synchronized to another head and told, `stepOld` tells the owner a passed task stays in implementing (the review's
red case). -/
theorem refutes_told : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.1

/-- Merged into another issue's branch at the passed head, `stepOld` moves the passed task on again. -/
theorem refutes_merged_into_issue : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.2.1

/-- Site 5's move of 22:52Z: the rule gives the recorded pull request and no effect at the own pull request event of a
passed task whose own pull request merged to main at its passed head; `stepNoGuard` moves it into its retro hold. -/
theorem refutes_pull_request : ¬ PullRequestEventRule stepNoGuard := by
||||||| base
/-- Site 5: the rule gives no effect at a merged passed task's own pull request event; today's gave three. -/
theorem refutes_pull_request : ¬ PullRequestEventRule movesMerged := by
=======
/-- The facts a site 5 refutation reads, for the plant `f` at a state `s` whose task `b` passed and its own pull
request `pr`: the event is own and names `b`, at index 0, whose steps passed; and `f`'s answer is not the pull request
recorded and nothing more. -/
def Site5 (f : State → Event → State × List Effect) (s : State) (pr : PullRequest) (tells : Bool) : Prop :=
  PullRequestRules.Own s (prEvent pr tells).pullRequest ∧
    PullRequestRules.namedTask s (prEvent pr tells).pullRequest = some 0 ∧
    stepsPassed (s.tasks.getD 0 default) = true ∧
    f s (prEvent pr tells) ≠ (PullRequestRules.recorded s (prEvent pr tells).pullRequest, [])

instance (f : State → Event → State × List Effect) (s : State) (pr : PullRequest) (tells : Bool) :
    Decidable (Site5 f s pr tells) := by unfold Site5; infer_instance

/-- What the plants do. `stepOld`, at a passed `b` not on main: open at the passed head, it moves `b` into its retro
hold (two notices and the end of its step); synchronized to another head and told, it tells the owner the pull request
is missing, so `b` "stays in implementing", and so where `b`'s last step is a reviewer's; merged into another issue's
branch at the passed head, it moves `b` on again into its retro hold. `stepNoGuard`, at `b` on main, its own pull
request merged to main at the passed head, moves `b` into its retro hold. -/
theorem site5_facts :
    Site5 stepOld (passedBefore openAtHead) openAtHead false ∧
    Site5 stepOld (passedBefore openElsewhere) openElsewhere true ∧
    Site5 stepOld (passedBefore mergedIntoIssue) mergedIntoIssue false ∧
    Site5 stepOld (passedReviewLast openElsewhere) openElsewhere true ∧
    Site5 stepNoGuard (passedBefore mergedToMainPr) mergedToMainPr false ∧
    onMain ((passedBefore openAtHead).tasks.getD 0 default) = false ∧
    onMain ((passedBefore openElsewhere).tasks.getD 0 default) = false ∧
    onMain ((passedBefore mergedIntoIssue).tasks.getD 0 default) = false ∧
    onMain ((passedReviewLast openElsewhere).tasks.getD 0 default) = false ∧
    onMain ((passedBefore mergedToMainPr).tasks.getD 0 default) = true ∧
    (stepOld (passedBefore openAtHead) (prEvent openAtHead false)).2.map (·.kind) =
      [EffectNotice, EffectNotice, EffectEndStep] ∧
    ((stepOld (passedBefore openAtHead) (prEvent openAtHead false)).1.tasks.map (·.state)) = [TaskHeldForChildren] ∧
    (stepOld (passedBefore openElsewhere) (prEvent openElsewhere true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (stepOld (passedReviewLast openElsewhere) (prEvent openElsewhere true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (stepOld (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false)).2.any (·.kind == EffectEndStep) = true ∧
    ((stepOld (passedBefore mergedIntoIssue) (prEvent mergedIntoIssue false)).1.tasks.map (·.state)) =
      [TaskHeldForChildren] ∧
    ((stepNoGuard (passedBefore mergedToMainPr) (prEvent mergedToMainPr false)).1.tasks.map (·.state)) =
      [TaskHeldForChildren] := by
  decide +kernel

/-- A plant whose site 5 facts hold holds no passed task there. -/
theorem refutes_of {f : State → Event → State × List Effect} {s : State} {pr : PullRequest} {tells : Bool}
    (hf : Site5 f s pr tells) : ¬ HeldCompletion.PassedHolds f := by
  intro h
  obtain ⟨ho, hn, hp, hne⟩ := hf
  exact hne (h s 200 (prEvent pr tells).pullRequest 0 ho hn hp)

/-- Open at the passed head, `stepOld` moves the passed task. -/
theorem refutes_open : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.1

/-- Synchronized to another head and told, `stepOld` tells the owner a passed task stays in implementing (the review's
red case). -/
theorem refutes_told : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.1

/-- Merged into another issue's branch at the passed head, `stepOld` moves the passed task on again. -/
theorem refutes_merged_into_issue : ¬ HeldCompletion.PassedHolds stepOld := refutes_of site5_facts.2.2.1

/-- Site 5's move of 22:52Z: the rule gives the recorded pull request and no effect at the own pull request event of a
passed task whose own pull request merged to main at its passed head; `stepNoGuard` moves it into its retro hold. -/
theorem refutes_pull_request : ¬ PullRequestEventRule stepNoGuard := by
>>>>>>> main854
  intro h
<<<<<<< worktree
  obtain ⟨ho, hc, hn, hI, hp, hne⟩ := site5_facts.2.2.2.2.1
  have h1 := h (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) rfl rfl
  rw [← pull_request_event_rule (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) rfl rfl] at h1
  exact hne (h1.trans (HeldCompletion.passed_holds _ 200 _ 0 ho hc rfl hn hI hp))
||||||| base
  have h1 := h (passedBefore PullRequestMerged) prEvent rfl
  have h2 := pull_request_event_rule (passedBefore PullRequestMerged) prEvent rfl
  have hp : movesMerged (passedBefore PullRequestMerged) prEvent = todayOut := by
    simp only [movesMerged, and_self, ↓reduceIte]
  rw [hp, ← h2] at h1
  have := congrArg (fun o : State × List Effect => o.2.length) h1
  simp only [controls.2.2.2.1, controls.2.2.2.2.2.1, List.length_nil] at this
  exact absurd this (by decide)
=======
  obtain ⟨ho, hn, hp, hne⟩ := site5_facts.2.2.2.2.1
  have h1 := h (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) rfl
  rw [← pull_request_event_rule (passedBefore mergedToMainPr) (prEvent mergedToMainPr false) rfl] at h1
  exact hne (h1.trans (HeldCompletion.passed_holds _ 200 _ 0 ho hn hp))
>>>>>>> main854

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
