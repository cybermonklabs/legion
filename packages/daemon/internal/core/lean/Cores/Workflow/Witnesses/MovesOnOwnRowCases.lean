import Cores.Workflow.PullRequestRules

/-!
# Why `MovesOnOwnRow` names the merge's cases (INFRA-6532)

Main's statement at a159b46f (`PullRequestRules.lean:523` there) says a pull request event moves a task only on a
completed row of the task's own current step: where the output's tasks differ from the input's, the event names a task
`Judged` on `stepRow` (it stands in implementing and that row holds a completion), and the output is that row's move,
or the hold's end. `MainMovesOnOwnRow` copies it word for word.

This branch adds two answers to a pull request event, and this module measures each against that statement on the
copy's own `step`:

- **R13's merge with nothing of its own to merge** (LEGION 2026-12-20 17:31Z): a pull request the issue links, not the
  task's own, merged to main finishes the merge of the task it names. `linked_finishes` shows the copy makes `m`
  verifying and takes its merge, so the tasks differ; `m` stands at its merge, so `Judged` is false of it, and
  `linked_finish_breaks_main` refutes main's statement on the copy. `linked_new_form` shows the state and the event
  meet the first disjunct of this branch's `MovesOnOwnRow`.
- **LEGION's rule 2** (2026-12-18 23:44Z, Go's `core/workflow/held.go:33-34`): a task's own pull request at its merge.
  Its start enters the task's merge (`enter`), and the entry of a merge whose task's own pull request merged to main
  takes that merge (`takesMergeAtMove`, `takeMerge`: the task verifying). `rule2_takes_merge` shows it on `takeState`
  (`m`'s own pull request #45 recorded merged to main, no merger run open, no link holding the close, #60 opening):
  `m` is verifying and the tasks differ, while `Judged` is false of `m`, so `rule2_breaks_main` refutes main's
  statement there, and `rule2_new_form` shows the state and the event meet the second disjunct of this branch's
  `MovesOnOwnRow`. `rule2_held_control`: with a link holding the close the entry takes nothing, and the tasks stay.
  `rule2_keeps_tasks` gives three more cases where the tasks stay (the tell beside the open run, the run end, and the
  merger's start with no run open), each answering as `PullRequestRules.atMerge` says.
- `main_holds_at_implementer` is the control: an implementing task whose own pull request opens at its implementer's
  completed commit moves on that row, so the tasks differ and main's statement holds of the copy there, with its
  `Judged`, its row and its `moved` output.
-/

namespace Workflow.Witnesses.MovesOnOwnRowCases

open Workflow PullRequestRules

/-- Main's `MovesOnOwnRow` at a159b46f, copied word for word. -/
def MainMovesOnOwnRow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → (stepFn s e).1.tasks ≠ s.tasks →
    ∃ ti, namedTask s e.pullRequest = some ti ∧
      Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) ∧
      (Progress.CompletionsCompleted s → (stepRow s (s.tasks.getD ti default)).completed ≠ 0) ∧
      ((stepRow s (s.tasks.getD ti default)).commit = e.pullRequest.pullRequest.head ∧
          stepFn s e = moved s e.«at» e.pullRequest ti (s.tasks.getD ti default)
            (stepRow s (s.tasks.getD ti default)) ∨
        SettledAt e.pullRequest.pullRequest (stepRow s (s.tasks.getD ti default)).commit ∧
          (stepFn s e = onMainApplied s e.«at» e.pullRequest ti (s.tasks.getD ti default)
              (stepRow s (s.tasks.getD ti default)) ∨
            stepFn s e = refused s e.«at» e.pullRequest ti (s.tasks.getD ti default)
              (stepRow s (s.tasks.getD ti default))))

/-! ## The states -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` stands at its merge, the only step of its line, running with no wait, with no pull request of its own
(`pullState` empty) and its branch read clear. -/
def mergeTask : Task :=
  { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning, branchClear := true }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- The issue in generation 3 with `m` at its merge, its merger's run of entry 1 open and owed by effect 2; no link
holds the close and none closed unmerged. -/
def mergeClear : State :=
  { (default : State) with
    issue := "L-208", generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true,
    lastEffect := 2, runs := [mergerRun], openRuns := [mergerOpenRun],
    owed := [{ (default : Owed) with task := "m", place := 1, role := Merger, entry := 1, effect := 2 }] }

/-- `mergeClear` with no merger run open: the state after a run end, or before the first start. -/
def mergeNoRun : State := { mergeClear with openRuns := [], owed := [] }

/-- The issue's linked pull request #5, merged to main as the issue's (not into another issue's branch). -/
def linkedPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestMerged, head := "h5", repo := "r", number := 5 }

/-- #5's merge, which is not `m`'s own pull request. -/
def linkedEvent : PullRequestEvent := { task := "m", own := false, tells := false, pullRequest := linkedPull }

def linkedFact : Event := NewPullRequest 300 linkedEvent

/-- `m`'s own pull request #60 opening. -/
def pr60open : PullRequestEvent :=
  { task := "m", own := true, tells := false,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h60", repo := "r", number := 60 } }

/-- `m`'s own pull request #45 merged into another issue's branch. -/
def pr45merged : PullRequestEvent :=
  { task := "m", own := true, tells := false,
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true,
                                                  head := "h45", repo := "r", number := 45 } }

/-! ## R13's merge with nothing of its own to merge -/

/-- **The linked merge finishes `m`'s merge**: `m` is verifying, the runner is told to take the merge, naming #5, and
the tasks differ from the input's. -/
theorem linked_finishes :
    (step mergeClear linkedFact).1.tasks ≠ mergeClear.tasks ∧
      ((step mergeClear linkedFact).1.tasks.getD 0 default).state = TaskVerifying ∧
      (step mergeClear linkedFact).2.any
        (fun f => f.kind == EffectFinishMerge && f.step.task == "m" && f.merge.number == 5) = true := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **Main's statement is false of the copy at that finish**: the event names `m`, whose phase is merging, so `Judged`
is false of it on every row, while the copy's tasks differ. -/
theorem linked_finish_breaks_main : ¬ MainMovesOnOwnRow step := by
  intro h
  obtain ⟨ti, hti, hJ, -⟩ := h mergeClear linkedFact rfl linked_finishes.1
  have h0 : namedTask mergeClear linkedFact.pullRequest = some 0 := by decide +kernel
  obtain rfl : ti = 0 := Option.some.inj (hti.symm.trans h0)
  exact absurd hJ (by decide +kernel)

/-- **The first disjunct of this branch's statement names that answer**: the event is not `m`'s own, its pull request
merged to main as the issue's, it names the task at index 0, and the copy's output is the merge's finish
(`settleMergeFinish`, naming #5). -/
theorem linked_new_form :
    linkedEvent.own = false ∧ mergedToMain linkedPull = true ∧
      taskIndex mergeClear.tasks linkedEvent.task = (0, true) ∧
      step mergeClear linkedFact =
        ((settleMergeFinish { s := mergeClear, effects := [], «at» := 300 } 0 { repo := "r", number := 5 }).s,
          (settleMergeFinish { s := mergeClear, effects := [], «at» := 300 } 0 { repo := "r", number := 5 }).effects) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## Rule 2 at a task's merge -/

/-- **Three rule 2 cases where the tasks stay**: at the tell beside the open run (#60 opening), at the run end (#45
merged into another issue's branch) and at the merger's start with no run open on a task whose own pull request has not
merged, the copy answers as `PullRequestRules.atMerge` says and leaves the tasks as they were, writing the open runs,
the owed starts and the effects alone; `Judged` is false of `m` there. -/
theorem rule2_keeps_tasks :
    (step mergeClear (NewPullRequest 300 pr60open)).1.tasks = mergeClear.tasks ∧
      (step mergeClear (NewPullRequest 300 pr45merged)).1.tasks = mergeClear.tasks ∧
      (step mergeNoRun (NewPullRequest 300 pr60open)).1.tasks = mergeNoRun.tasks ∧
      step mergeClear (NewPullRequest 300 pr60open) = atMerge mergeClear 300 pr60open mergeTask ∧
      step mergeClear (NewPullRequest 300 pr45merged) = atMerge mergeClear 300 pr45merged mergeTask ∧
      step mergeNoRun (NewPullRequest 300 pr60open) = atMerge mergeNoRun 300 pr60open mergeTask ∧
      (step mergeClear (NewPullRequest 300 pr60open)).2.map (·.kind) =
        [EffectRunPullRequest, EffectRoleMessage] ∧
      (step mergeClear (NewPullRequest 300 pr45merged)).1.openRuns = [] ∧
      (step mergeNoRun (NewPullRequest 300 pr60open)).2.any
        (fun f => f.kind == EffectOweTask && f.owe.role == Merger && f.owe.task == "m") = true ∧
      ¬ Judged mergeTask (stepRow mergeClear mergeTask) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `m` at its merge with its own pull request #45 recorded merged to main, as a re-admission leaves a task whose move
into the merge took nothing while a link held the close: no merger run open in this generation, no link holding the
close now. -/
def takeTask : Task := { mergeTask with pullState := PullRequestMerged, pullRepo := "r", pullNumber := 45 }

def takeState : State := { mergeNoRun with tasks := [takeTask] }

/-- **Rule 2's start takes a merge already made**: at #60 opening, the copy enters `m`'s merge, whose own pull request
merged to main, so it takes that merge (`take_merge`): `m` is verifying and the tasks differ. -/
theorem rule2_takes_merge :
    (step takeState (NewPullRequest 300 pr60open)).1.tasks ≠ takeState.tasks ∧
      ((step takeState (NewPullRequest 300 pr60open)).1.tasks.getD 0 default).state = TaskVerifying ∧
      (step takeState (NewPullRequest 300 pr60open)).2.map (·.kind) = [EffectTakeMerge] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **Main's statement is false of the copy at rule 2**: the event names `m`, whose phase is merging, so `Judged` is
false of it, while the copy's tasks differ. -/
theorem rule2_breaks_main : ¬ MainMovesOnOwnRow step := by
  intro h
  obtain ⟨ti, hti, hJ, -⟩ := h takeState (NewPullRequest 300 pr60open) rfl rule2_takes_merge.1
  have h0 : namedTask takeState (NewPullRequest 300 pr60open).pullRequest = some 0 := by decide +kernel
  obtain rfl : ti = 0 := Option.some.inj (hti.symm.trans h0)
  exact absurd hJ (by decide +kernel)

/-- **The second disjunct of this branch's statement names that answer**: the event names the task at index 0, which
stands at its merge, and the copy's output is `atMerge`. -/
theorem rule2_new_form :
    namedTask takeState pr60open = some 0 ∧ CaseRules.phaseOf (takeState.tasks.getD 0 default) = Merging ∧
      step takeState (NewPullRequest 300 pr60open) = atMerge takeState 300 pr60open (takeState.tasks.getD 0 default) := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **Its control**: with a link holding the close the entry takes nothing (`takesMergeAtMove` false), and the tasks
stay. -/
theorem rule2_held_control :
    (step { takeState with closeHeld := true } (NewPullRequest 300 pr60open)).1.tasks = takeState.tasks := by
  decide +kernel

/-! ## The control: an implementing task moves on its own completed row -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- `a` stands at its implementer's step, which completed at `h2`. -/
def implTask : Task :=
  { (default : Task) with id := "a", line := [implStep, mergeStep], «at» := 1, state := TaskRunning }

def implAt : State :=
  { (default : State) with
    issue := "L-208", generation := 3, owner := "L-1/architect", runningAgentsKnown := true, tasks := [implTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1,
                                    given := true }],
    rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, completed := 1, commit := "h2" }] }

/-- `a`'s own pull request opening at its implementer's commit. -/
def prA : PullRequestEvent :=
  { task := "a", own := true, tells := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", repo := "r", number := 2 } }

/-- **The control**: at `a`'s own pull request, opening at its implementer's commit, the copy moves `a` on that row, so
the tasks differ and main's statement holds there: the event names `a`, `Judged` holds of it on `stepRow`, the row's
commit is the pull request's head, and the output is that row's move (`moved`). -/
theorem main_holds_at_implementer :
    (step implAt (NewPullRequest 300 prA)).1.tasks ≠ implAt.tasks ∧
      namedTask implAt prA = some 0 ∧ Judged implTask (stepRow implAt implTask) ∧
      (stepRow implAt implTask).commit = prA.pullRequest.head ∧
      step implAt (NewPullRequest 300 prA) = moved implAt 300 prA 0 implTask (stepRow implAt implTask) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.linked_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms linked_finishes
/--
info: 'Workflow.Witnesses.MovesOnOwnRowCases.linked_finish_breaks_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms linked_finish_breaks_main
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.linked_new_form' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms linked_new_form
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.rule2_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule2_keeps_tasks
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.rule2_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule2_takes_merge
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.rule2_breaks_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule2_breaks_main
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.rule2_new_form' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule2_new_form
/-- info: 'Workflow.Witnesses.MovesOnOwnRowCases.rule2_held_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule2_held_control
/--
info: 'Workflow.Witnesses.MovesOnOwnRowCases.main_holds_at_implementer' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms main_holds_at_implementer

end Workflow.Witnesses.MovesOnOwnRowCases
