import Cores.Workflow.Step

namespace Workflow.Witnesses.TechnicalDispatch

private def implementation : State :=
  let line : List LineStep := [
    { phase := Implementing, role := Implementer, implements := true, claim := "worker" },
    { phase := Testing, role := Tester, claim := "tester" }]
  let pull : PullRequest :=
    { state := PullRequestOpen, head := "h1", repo := "o/r", number := 42, approval := ⟨true, "h1"⟩ }
  let task : Task := { id := "a", «at» := 1, state := TaskRunning, line }
  let run : Run := { task := "a", place := 1, role := Implementer, claim := "worker", entry := 1, given := true }
  { issue := "LEG-7", tree := "LEG-7", generation := 3, tasks := [task], pullRequest := pull, runs := [run] }

private def held : State :=
  let row : Row :=
    { task := "a", place := 1, role := Implementer, commit := "h2", record := "implementation", completed := 200 }
  { implementation with rows := [row] }

private def observation (cause : String) : PullRequestEvent :=
  { task := "a", cause, newWork := true, pullRequest := { held.pullRequest with head := "h2" } }

/-- A checks observation has the identity and head needed by the old gate premise, but does not
apply the held completion. Planting the old dispatch moves it past implementing. -/
theorem checks_do_not_run_the_implementing_gate :
    let p := observation CauseChecks
    let actual := step held (NewPullRequest 300 p)
    let oldDispatch := pullRequestEvent held 300 p
    held.ownsPullRequest p.pullRequest = true ∧ p.cause ≠ CauseReview ∧ roundOnly p.cause = false ∧
    standing (held.tasks.headD default) = Implementing ∧
    (held.rows.headD default).completed = 200 ∧ (held.rows.headD default).commit = p.pullRequest.head ∧
    appliesImplementation p.pullRequest = true ∧
    (actual.1.tasks.headD default).«at» = 1 ∧ (oldDispatch.1.tasks.headD default).«at» = 2 := by
  decide +kernel

/-- A technical-only observation would satisfy the old reset premise. Only taking the ordinary
fact through the gate should record a new head and reset the approval. -/
theorem technical_observation_keeps_approval :
    let p := observation CauseChecks
    let actual := step held (NewPullRequest 300 p)
    let ordinary := step held (NewPullRequest 300 (observation ""))
    let oldDispatch := pullRequestEvent held 300 p
    (resetBy (.change held.pullRequest p.pullRequest p.newWork)).isSome = true ∧
    actual.1.pullRequest.approval = ⟨true, "h1"⟩ ∧
    oldDispatch.1.pullRequest.approval = ⟨false, ""⟩ ∧
    ordinary.1.pullRequest.head = "h2" ∧ ordinary.1.pullRequest.approval = ⟨false, ""⟩ ∧
    (ordinary.1.tasks.headD default).«at» = 2 := by
  decide +kernel

/-- A normal implementation report still moves when the implementing gate reads a matching open pull request. -/
theorem ordinary_implementation_report_runs_gate :
    let r : Report :=
      { key := "implementer-1", task := "a", role := Implementer, claim := "worker", generation := 3,
        serving := 3, entry := 1, commit := "h1", body := "{}", record := "implementation" }
    let applied := step implementation (NewReport 200 r)
    (applied.1.tasks.headD default).«at» = 2 ∧
    applied.1.pullRequest.approval = ⟨true, "h1"⟩ ∧
    (applied.2.any fun f => f.kind == EffectReadMergeState) = false := by
  decide +kernel

end Workflow.Witnesses.TechnicalDispatch
