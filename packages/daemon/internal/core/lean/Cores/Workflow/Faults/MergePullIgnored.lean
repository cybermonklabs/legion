import Cores.Workflow.MergePullRules

/-!
# MergePullIgnored: today a task's own pull request at its merge moves nothing

Before LEGION's rule 2 (INFRA-6532, 2026-12-18 23:44Z, its run end 2026-12-19), the copy's `pullRequestEvent` moved only
an implementing task; at a task's merge it recorded the pull request and did nothing else. ClassifyB measured it on
#10082 0d2156a2 and main 6ad3bb3e (origin/infra-6532/classify-new-pr-at-merge dd9e8bd9,
`workflow/new_pull_at_merge_test.go`): after #45 merges into LEGION-209's branch and #60 opens onto main, the issue stays
in merging, M at {merge 0}, wait "", the merger run of entry 1 still open, no merger told and no start queued.

- `pullRequestEventToday`, `stepToday`: the plant, today's answer (`pullRequestEvent` without the case at the merge).
- `MergePullRule stepFn`: rule 2 over a step function: at every own pull request event of a task found standing at its
  merge, the output is `PullRequestRules.atMerge`'s. `merge_pull_rule_step`: the copy meets it.
- The three cases at `m`, the merge task of `mergeAt` (its merger's run of entry 1 open):
  - (i) `told`: #60 opens beside the open run. The copy tells the run's merger, and starts nothing; the plant does
    nothing.
  - the run end `ended`: #45 merges into another issue's branch. The copy ends the merger's run; the plant keeps it open.
  - (ii) `started`: #60 opens with no merger run open. The copy owes the merger's start; the plant does nothing.
  - `after_end_open_starts`: the run end, then #60 opens: the copy owes the merger's start, so the task has a next
    move; the plant leaves `m` at its merge with its old run.
- `refutes`: rule 2 refuses the plant. `control`: at an implementing task's own pull request event, and at an event
  that is not own, the plant and the copy agree.
-/

namespace Workflow.Faults.MergePullIgnored

open Workflow Workflow.MergePullRules

/-! ## The plant: today's answer -/

/-- Today's `pullRequestEvent`: a task's own pull request moves only an implementing task. -/
def pullRequestEventToday (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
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
  if row.commit == pr.head then
    if !s.lingers && letsImplementationMove pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The copy's `step` with today's pull request event. -/
def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then pullRequestEventToday s e.«at» e.pullRequest else step s e

/-! ## The rule over a step function -/

/-- Rule 2 over a step function: at every own pull request event of a task found standing at its merge, the output is
`PullRequestRules.atMerge`'s. -/
def MergePullRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (ti : Nat) (T : Task), e.kind = EventPullRequest → AtMerge s e.pullRequest ti T →
    stepFn s e = PullRequestRules.atMerge s e.«at» e.pullRequest T

/-- The copy's `step` meets rule 2. -/
theorem merge_pull_rule_step : MergePullRule step := by
  intro s e ti T he h
  have hs : step s e = pullRequestEvent s e.«at» e.pullRequest := by
    unfold step
    simp [he, EventPullRequest, EventReport, EventDelivered]
  rw [hs, pullRequestEvent_atMerge h]
  rfl

/-! ## The witness: `m` at its merge -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` stands at its merge, the only step of its line, running with no wait. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- `m`'s pull request #45 open; its merger's run of entry 1 open and owed by effect 2. -/
def mergeAt : State :=
  { (default : State) with
    issue := "L-208", generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true,
    lastEffect := 2,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h45", repo := "r", number := 45 },
    runs := [mergerRun], openRuns := [mergerOpenRun],
    owed := [{ (default : Owed) with task := "m", place := 1, role := Merger, entry := 1, effect := 2 }] }

/-- `m` at its merge with no merger run open: the state before the move started one, or after a run end. -/
def mergeNoRun : State := { mergeAt with openRuns := [], owed := [] }

def pr45merged : PullRequestEvent :=
  { task := "m", own := true, tells := false,
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true,
                                                  head := "h45", repo := "r", number := 45 } }

def pr60open : PullRequestEvent :=
  { task := "m", own := true, tells := false,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h60", repo := "r", number := 60 } }

/-- **(i)** #60 opens beside the open run: the copy gives the run #60's work and tells its merger, and starts nothing;
the plant does nothing. -/
theorem told :
    (step mergeAt (NewPullRequest 300 pr60open)).2.map (·.kind) = [EffectRunPullRequest, EffectRoleMessage] ∧
      ((step mergeAt (NewPullRequest 300 pr60open)).2.getD 0 default).step.entry = 1 ∧
      ((step mergeAt (NewPullRequest 300 pr60open)).2.getD 0 default).merge.number = 60 ∧
      ((step mergeAt (NewPullRequest 300 pr60open)).2.getD 1 default).message.«to» = "m" ∧
      (step mergeAt (NewPullRequest 300 pr60open)).1.openRuns = [mergerOpenRun] ∧
      (step mergeAt (NewPullRequest 300 pr60open)).1.owed = mergeAt.owed ∧
      (stepToday mergeAt (NewPullRequest 300 pr60open)).2 = [] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The run end**: #45 merges into another issue's branch. The copy ends the merger's run (its owed task withdrawn
as run end, its `end_step` stopped, the open run gone); the plant keeps it open and owed. -/
theorem ended :
    (step mergeAt (NewPullRequest 300 pr45merged)).2.map (·.kind) = [EffectMoot, EffectEndStep] ∧
      ((step mergeAt (NewPullRequest 300 pr45merged)).2.getD 0 default).moot.by_ = Core.RunEnd ∧
      (step mergeAt (NewPullRequest 300 pr45merged)).1.openRuns = [] ∧
      (step mergeAt (NewPullRequest 300 pr45merged)).1.owed = [] ∧
      (stepToday mergeAt (NewPullRequest 300 pr45merged)).2 = [] ∧
      (stepToday mergeAt (NewPullRequest 300 pr45merged)).1.openRuns = [mergerOpenRun] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **(ii)** #60 opens with no merger run open: the copy owes the merger's start at `m`'s merge; the plant does
nothing. -/
theorem started :
    (step mergeNoRun (NewPullRequest 300 pr60open)).2.any
        (fun f => f.kind == EffectOweTask && f.owe.role == Merger && f.owe.task == "m" && f.owe.place == 1) = true ∧
      (stepToday mergeNoRun (NewPullRequest 300 pr60open)).2 = [] := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

def afterEnd : State := (step mergeAt (NewPullRequest 300 pr45merged)).1

/-- **The next move**: the run end, then #60 opens: the copy owes the merger's start on #60; under the plant both
events do nothing, and `m` keeps its old run on #45 with no merger told of #60. -/
theorem after_end_open_starts :
    (step afterEnd (NewPullRequest 400 pr60open)).2.any
        (fun f => f.kind == EffectOweTask && f.owe.role == Merger && f.owe.task == "m") = true ∧
      (stepToday (stepToday mergeAt (NewPullRequest 300 pr45merged)).1 (NewPullRequest 400 pr60open)).2 = [] ∧
      (stepToday (stepToday mergeAt (NewPullRequest 300 pr45merged)).1 (NewPullRequest 400 pr60open)).1.openRuns =
        [mergerOpenRun] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- Rule 2 refuses the plant: at #60's opening beside the open run, rule 2 asks for the merger's tell, and the plant
emits nothing. -/
theorem refutes : ¬ MergePullRule stepToday := by
  intro h
  have hat : AtMerge mergeAt pr60open 0 mergeTask := ⟨rfl, by decide +kernel, rfl, by decide +kernel⟩
  have h1 := congrArg Prod.snd (h mergeAt (NewPullRequest 300 pr60open) 0 mergeTask rfl hat)
  have h2 : (PullRequestRules.atMerge mergeAt 300 pr60open mergeTask).2 ≠ [] := by decide +kernel
  exact h2 (h1.symm.trans told.2.2.2.2.2.2)

/-! ## The controls -/

/-- An implementing task `a` whose implementer completed at `h2`, its pull request opening at `h2`. -/
def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i",
                                                       implements := true }

def implAt : State :=
  { (default : State) with
    issue := "L-208", generation := 3, owner := "L-1/architect", runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", line := [implStep, mergeStep], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1,
                                    given := true }],
    rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, completed := 1, commit := "h2" }] }

def prA : PullRequestEvent :=
  { task := "a", own := true, tells := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", repo := "r", number := 2 } }

/-- **Control**: the plant and the copy agree at an implementing task's own pull request event (it moves on) and at an
event that is not own (nothing changes). -/
theorem control :
    stepToday implAt (NewPullRequest 300 prA) = step implAt (NewPullRequest 300 prA) ∧
      ((step implAt (NewPullRequest 300 prA)).1.tasks.getD 0 default).«at» = 2 ∧
      stepToday mergeAt (NewPullRequest 300 { pr60open with own := false }) =
        step mergeAt (NewPullRequest 300 { pr60open with own := false }) := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.MergePullIgnored.merge_pull_rule_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_pull_rule_step
/-- info: 'Workflow.Faults.MergePullIgnored.told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms told
/-- info: 'Workflow.Faults.MergePullIgnored.ended' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended
/-- info: 'Workflow.Faults.MergePullIgnored.started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms started
/-- info: 'Workflow.Faults.MergePullIgnored.after_end_open_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_end_open_starts
/-- info: 'Workflow.Faults.MergePullIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergePullIgnored.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.MergePullIgnored
