import Cores.Workflow.Step

namespace Workflow.PullRequestMergeWitness

/-- Task `a` at implementing, its own pull request merged at `h` as the loader reads it at the event (the event's fact
wrote the task's row first; the merge reads the task's own pull request since LEGION's rule of 2026-12-17 23:11Z), the
issue's pull request the one the state held before the event. -/
def before : State :=
  { (default : State) with
    issue := "LEG-7"
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h" }
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, pullState := PullRequestMerged, pullHead := "h"
      line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true },
               { (default : LineStep) with phase := Merging, role := Merger }] }]
    rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, commit := "h" }]
    owed := [{ effect := 1, claim := "merger", task := "a", place := 2, role := Merger, entry := 1 }]
    lastEffect := 1 }

def merged : Event := NewPullRequest 100
  { task := "a", own := true, tells := false,
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h" } }

theorem merged_event_enters_merge :
    before.pullRequest.state = PullRequestOpen ∧
    merged.pullRequest.pullRequest.state = PullRequestMerged ∧
    (step before merged).1.pullRequest.state = PullRequestMerged ∧
    ((step before merged).1.tasks.getD 0 default).«at» = 2 ∧
    ((step before merged).1.tasks.getD 0 default).state = TaskVerifying ∧
    ((step before merged).2.any fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded) = true ∧
    ((step before merged).2.any fun f => f.kind == EffectTakeMerge) = true ∧
    ((step before merged).2.any fun f => f.kind == EffectOweTask || f.kind == EffectJoin) = false := by
  decide +kernel

/-- info: 'Workflow.PullRequestMergeWitness.merged_event_enters_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_event_enters_merge

/-- The task's own pull request merged into another issue's branch, as the loader reads it both for the event's task
(`pullRequest`) and on the task itself (its own row, which the merge reads since LEGION's rule of 2026-12-17 23:11Z). -/
def mergedIntoBase : State :=
  { (default : State) with
    issue := "L-7", generation := 3
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true }
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, pullState := PullRequestMerged, pullMergedIntoIssueBase := true
      line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
               { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }]
    owed := [{ effect := 9, claim := "m", task := "a", place := 2, role := Merger, entry := 1 }]
    lastEffect := 9 }

def plannerReport : Event := NewReport 200
  { (default : Report) with
    key := "planner-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1
    commit := "h2", body := "{}", write := WriteWritten, record := "rec", version := 1, session := "s" }

theorem merged_into_issue_base_enters_merge :
    mergedIntoBase.pullRequest.state = PullRequestMerged ∧ mergedIntoBase.pullRequest.mergedIntoIssueBase = true ∧
    ((step mergedIntoBase plannerReport).1.tasks.getD 0 default).«at» = 2 ∧
    ((step mergedIntoBase plannerReport).2.any fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded) = true ∧
    ((step mergedIntoBase plannerReport).2.any fun f =>
      f.kind == EffectOweTask || f.kind == EffectJoin || f.kind == EffectTakeMerge) = false := by
  decide +kernel

/--
info: 'Workflow.PullRequestMergeWitness.merged_into_issue_base_enters_merge' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merged_into_issue_base_enters_merge

end Workflow.PullRequestMergeWitness
