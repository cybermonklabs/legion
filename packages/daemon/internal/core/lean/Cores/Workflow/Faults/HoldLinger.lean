import Cores.Workflow.StagedLinger

namespace Workflow.Faults.HoldLinger

private def planning : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning,
      line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
               { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }] }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }],
    openRuns := [{
      generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1,
      retroOpen := false }] }

private def report : Event := NewReport 200
  { (default : Report) with
    key := "planner-1", claim := "p", role := Planner, task := "a",
    generation := 3, serving := 3, entry := 1, commit := "h1", body := "{}", record := "rec", version := 1,
    session := "s" }

private def lingering : State := { planning with lingers := true }

private def vetoed (answer : State × List Effect) : Bool :=
  (answer.1.tasks.getD 0 default).«at» == 1 && answer.1.applied.any (·.key == "planner-1") &&
    answer.2.any (fun f => f.kind == EffectRefuse && f.refuse.status == 409 && f.refuse.code == "TREE_LINGERING")

/-- The branch is reachable with a current run and a current report. The refusal spends the report. -/
theorem witness : StagedLinger lingering ∧ vetoed (step lingering report) = true :=
  ⟨rfl, by decide +kernel⟩

/-- Turning off just the linger on the same report owes the next start. -/
theorem control : vetoed (step planning report) = false ∧
    (step planning report).1.owed.any (fun o => o.task == "a" && o.place == 2 && o.role == Implementer) = true := by
  decide +kernel

/-- Remove the report veto, leaving the stored linger and all non-report events alone. -/
private def bypassReportVeto (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then
    let (after, effects) := step { s with lingers := false } e
    ({ after with lingers := s.lingers }, effects)
  else step s e

/-- The witness detects removing the report veto; it is not a predicate on the input flag alone. -/
theorem plant_refuted : StagedLinger (bypassReportVeto lingering report).1 ∧
    vetoed (bypassReportVeto lingering report) = false := by
  exact ⟨rfl, by decide +kernel⟩

end Workflow.Faults.HoldLinger
