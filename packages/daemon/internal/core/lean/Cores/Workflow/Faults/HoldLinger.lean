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

/-- For this current planner run, the staged branch spends the report and refuses it without
moving the task or owing another start (`core/workflow/step.go:213–214`). The same admitted
report on a loaded state with no linger owes the implementing start.

The loader uses the tree's stored linger (`corerun/workflowcore/load.go:67–80`). Expiry alone
does not clear that flag (`record/record.go:639–650`). Readmission clears it
(`admit/admit.go:2387–2399`); an accepted next-change request, or its accepted merge-read
answer, clears it through `continueChange` (`admit/merged_new_work.go:109–112`). Those are
daemon record writes before a later load, not `Workflow.step` events. The second branch is
a fresh input after that boundary, not replay of the spent report. -/
theorem staged_report_outcome (flag : Bool) :
    let s := { planning with lingers := flag }
    let (out, effects) := step s report
    if flag then
      StagedLinger out ∧ vetoed (out, effects) = true ∧
        out.tasks = s.tasks ∧ out.runs = s.runs ∧ out.owed = s.owed
    else
      ¬ StagedLinger out ∧ vetoed (out, effects) = false ∧
        out.owed.any (fun o => o.task == "a" && o.place == 2 && o.role == Implementer) = true := by
  cases flag <;> dsimp only <;> simp only [Bool.false_eq_true, ↓reduceIte, ite_true, StagedLinger]
  · exact ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩
  · exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- After the root leaves, the store keeps the planner entry but closes its open run before
the next fact loads it. The late report still spends its key and refuses without creating a
start. The control and the flag-clearing boundaries are in `staged_report_outcome`.
`TestRootLingerEndsNonExemptMemberRunsBeforeTheNextFact` exercises the same outcome on the
real engine (Job `daemon-go-8hgzf`); skipping the run-end rule fails its loader check
(Job `daemon-go-lwf62`). -/
theorem staged_late_report_after_leave :
    let s := { lingering with openRuns := [] }
    let (out, effects) := step s report
    StagedLinger out ∧ vetoed (out, effects) = true ∧
      out.tasks = s.tasks ∧ out.runs = s.runs ∧ out.owed = [] ∧ out.openRuns = [] := by
  unfold StagedLinger
  decide +kernel

end Workflow.Faults.HoldLinger
