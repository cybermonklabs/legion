import Cores.Workflow.Step

namespace Workflow.Witnesses.TechnicalDispatch

private def implementation : State :=
  let line : List LineStep := [
    { (default : LineStep) with phase := Implementing, role := Implementer, implements := true, claim := "worker" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "tester" }]
  let pull : PullRequest :=
    { (default : PullRequest) with
      state := PullRequestOpen, head := "h1", repo := "o/r", number := 42, approval := ⟨true, "h1"⟩ }
  let task : Task := { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line }
  let run : Run := { (default : Run) with
    task := "a", place := 1, role := Implementer, claim := "worker", entry := 1, given := true }
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 3, tasks := [task], pullRequest := pull, runs := [run] }

private def held : State :=
  let row : Row :=
    { (default : Row) with
      task := "a", place := 1, role := Implementer, commit := "h2", record := "implementation", completed := 200 }
  { implementation with rows := [row] }

private def observation (cause : String) : PullRequestEvent :=
  { (default : PullRequestEvent) with
    task := "a", cause, newWork := true, pullRequest := { held.pullRequest with head := "h2" } }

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
      { (default : Report) with
        key := "implementer-1", task := "a", role := Implementer, claim := "worker", generation := 3,
        serving := 3, entry := 1, commit := "h1", body := "{}", record := "implementation" }
    let applied := step implementation (NewReport 200 r)
    (applied.1.tasks.headD default).«at» = 2 ∧
    applied.1.pullRequest.approval = ⟨true, "h1"⟩ ∧
    (applied.2.any fun f => f.kind == EffectReadMergeState) = false := by
  decide +kernel

private def conflictedReview : State :=
  let line : List LineStep := [
    { (default : LineStep) with phase := Implementing, role := Implementer, implements := true, claim := "worker" },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "reviewer" },
    { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }]
  let task : Task := { (default : Task) with id := "a", «at» := 2, state := TaskRunning, line, round := 7 }
  let run : Run := { (default : Run) with
    task := "a", place := 2, role := Reviewer, claim := "reviewer", entry := 1, given := true }
  { implementation with
    tasks := [task], runs := [run], lastEffect := 7,
    pullRequest := { implementation.pullRequest with conflictingHead := "h1" } }

private def conflictReport : Report :=
  { (default : Report) with
    key := "review-1", task := "a", role := Reviewer, claim := "reviewer", generation := 3,
    serving := 3, entry := 1, commit := "h1", body := "{}", record := "review", version := 1 }

private def conflictRow : Row :=
  let row : Row :=
    { (default : Row) with
      task := "a", place := 2, role := Reviewer, claim := "reviewer", commit := "h1",
      record := "review", version := 1, report := "{}", completed := 200 }
  { row with decision.deferred := deferredStuck conflictedReview.pullRequest row }

private def conflictPrefix : Stepping :=
  let start : Stepping := { s := conflictedReview, «at» := 200, effects := [] }
  let taken := spend start conflictReport
  let taken := { taken with s.rows := [conflictRow], s.movedAt := 200 }
  endRound (settleRound (clearRound taken 0).2 0 conflictRow byCompletion 200 default default default) 0

/-- Plain settlement omits a technical Open and Read and the prior round's final Answered Close. -/
theorem deferred_report_needs_suffix :
    let old := settleAttestations conflictPrefix
    let out := step conflictedReview (NewReport 200 conflictReport)
    out ≠ (old.s, old.effects) ∧
    out = report.finishStep conflictedReview 200 conflictPrefix true conflictRow
      conflictedReview.pullRequest Reviewer "a" 7 ∧
    out.2.map (·.kind) = [EffectOpen, EffectReadMergeState, EffectClose] := by
  decide +kernel

/-- A draft observation is not a close fact. Sending it through the old gate would end the
hold, or overwrite the pull request on a passed task. A real close still ends the hold. -/
theorem technical_observation_does_not_end_or_record_a_hold :
    let p := { observation CauseDraftObserved with
      pullRequest := { (observation "").pullRequest with state := PullRequestClosed } }
    let actual := step held (NewPullRequest 300 p)
    let ordinary := step held (NewPullRequest 300 { p with cause := "" })
    let oldDispatch := pullRequestEvent held 300 p
    let passed := { held with tasks := held.tasks.map (fun t => { t with state := TaskPassed }) }
    let actualPassed := step passed (NewPullRequest 300 p)
    let oldPassed := pullRequestEvent passed 300 p
    actual.1.tasks = held.tasks ∧ actual.1.owed = [] ∧ actual.1.agentWaiters = [] ∧
    (oldDispatch.2.any fun f => f.kind == EffectEndStep) = true ∧ ordinary = oldDispatch ∧
    actualPassed.1.pullRequest = passed.pullRequest ∧ oldPassed.1.pullRequest.state = PullRequestClosed := by
  decide +kernel

/-- A repeat refusal keeps a technical wait that would be withdrawn if this path ran the
taken-report suffix. -/
theorem repeated_receipt_does_not_run_report_suffix :
    let pending : WorkPoint := ⟨ObligationTechnicalRead, "LEG-7/gone/2/technical-read", 7⟩
    let s := { implementation with
      tasks := implementation.tasks.map (fun t => { t with state := TaskVerifying }),
      receipts := [⟨"merger", "h1", 3, 1⟩], technicalReads := [pending] }
    let r : Report :=
      { (default : Report) with
        key := "again", task := "a", claim := "merger", commit := "h1", role := Merger, generation := 3, serving := 0 }
    let out := step s (NewReport 300 r)
    let planted := reconcileTechnicalReads { s := out.1, effects := out.2, «at» := 300 } s default
    out.1.technicalReads = [pending] ∧ out.1.applied = [] ∧
    out.2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
      [(EffectRefuse, 409, "HANDOFF_ALREADY_RECORDED")] ∧
    planted.s.technicalReads = [] ∧ planted.effects.map (·.kind) = [EffectRefuse, EffectMoot] := by
  decide +kernel

private def observationResult (s : State) (p : PullRequestEvent) : Int64 × String × Bool × List String :=
  let out := step s (NewPullRequest 300 p)
  ((out.1.tasks.headD default).«at», out.1.pullRequest.head, out.1.pullRequest.approval.yes, out.2.map (·.kind))

#eval [observationResult held (observation CauseChecks), observationResult held (observation "")]

#eval
  let out := step conflictedReview (NewReport 200 conflictReport)
  let expected := report.finishStep conflictedReview 200 conflictPrefix true conflictRow
    conflictedReview.pullRequest Reviewer "a" 7
  (out.2.map (·.kind), expected.2.map (·.kind),
   out.1.rows.map (fun r => (r.place, r.completed, r.decision.deferred.episode)),
   expected.1.rows.map (fun r => (r.place, r.completed, r.decision.deferred.episode)))

end Workflow.Witnesses.TechnicalDispatch
