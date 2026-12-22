import Cores.Workflow.ProofsBase

/-!
# Witnesses for restated clauses of `valid_report_advances`

Each theorem is a concrete run of the copy that an earlier statement of the clause got wrong, kept so
the restated clause stays tied to the behaviour that forced it.
-/

namespace Workflow.Witnesses

open Workflow

def lineStep (phase role claim : String) (impl : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements := impl }

/-! ## A live retro hold keeps its told record and every obligation -/

def holdTask : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning, retroHeldTold := ["SIGNOFF_CHILD_OPEN"],
  line := [lineStep Merging Merger "m"] }

def holdState : State := { (default : State) with
  tasks := [holdTask],
  pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true },
  openChildren := [{ (default : OpenChild) with key := "L-8", status := "todo" }],
  owed := [{ (default : Owed) with task := "x", effect := 9 }] }

def holdStepping : Stepping := { s := holdState, effects := [], «at» := 0 }

/-- The retro hold's reset applies only when no hold applies: a hold that still applies keeps its told
record, withdraws nothing, and only tells. -/
theorem live_hold_keeps_record_and_obligations :
    let out := holdsStart holdStepping holdTask false default { (default : Notice) with kind := "phase-finished" }
    out.1 = true ∧
    (out.2.s.tasks.getD 0 default).retroHeldTold = ["SIGNOFF_CHILD_OPEN"] ∧
    out.2.s.owed = holdState.owed ∧ out.2.effects.map (·.kind) = [EffectNotice] := by
  decide +kernel

/-! ## A held attesting pass ends its reporting run's step -/

def gatedRun (place : Int64) (role claim : String) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry := 1, given := true }

def gatedState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskRunning,
      line := [lineStep Implementing Implementer "i" true, lineStep Testing Tester "t", lineStep Merging Merger "m"] },
    { (default : Task) with
      id := "z", «at» := 1, state := TaskRunning, line := [lineStep Planning Planner "q"] }],
  runs := [gatedRun 1 Implementer "i", gatedRun 2 Tester "t"] }

def gatedReport : Report := { (default : Report) with
  key := Tester ++ "-1", claim := "t", role := Tester, task := "a", generation := 3, serving := 3, entry := 1,
  commit := "h2", verdict := VerdictPass, body := "{}", record := "rec", version := 1,
  session := "s" }

def gatedStepping : Stepping := { s := gatedState, effects := [], «at» := 200 }

/-- The gate, which task `z` keeps shut, holds the tester's pass and emits only `a`'s ancestry read (doc.go:569-574:
the read is asked wherever the gate is read, as LEGION ruled on 2026-12-15, 22:33Z), yet the move ends the reporting
run: task `a` stays running at testing, waiting for attestation, nothing owed, its row recorded. -/
theorem held_pass_ends_run :
    (passAttested gatedStepping 0).1 = true ∧
    (passAttested gatedStepping 0).2.effects = [{ (default : Effect) with
      id := 1, kind := EffectReadInputs, inputs := { task := "a", attempt := 0, position := 2, entry := 1 } }] ∧
    (moveOn gatedStepping 0 default default { (default : StepRecord) with role := Tester }).effects.map (·.kind) =
      [EffectReadInputs, EffectEndStep] ∧
    let out := step gatedState (NewReport 200 gatedReport)
    (out.1.tasks.getD 0 default).«at» = 2 ∧ (out.1.tasks.getD 0 default).state = TaskRunning ∧
    (out.1.tasks.getD 0 default).wait = WaitAttestation ∧ out.1.owed = [] ∧
    out.1.rows.any (fun row => row.task == "a" && row.place == 2 && row.record == "rec") = true ∧
    out.2.map (·.kind) = [EffectReadInputs, EffectEndStep] := by
  decide +kernel

/-! ## A deferred repair can change a quiet pass -/

private def quietRepair : Stepping :=
  let t : Task := { (default : Task) with
    id := "a"
    «at» := 1
    state := TaskRunning
    wait := WaitAttestation
    line := [lineStep Implementing Implementer "i" true]
    ciFix := some { (default : CIFix) with place := 1, entry := 7, head := "h1" } }
  let row : Row := { (default : Row) with
    task := "a"
    place := 1
    role := Implementer
    claim := "i"
    completed := 100
    commit := "h1"
    report := "completed primary"
    verdict := VerdictPass }
  { s := { (default : State) with attests := true, tasks := [t], rows := [row] }, effects := [], «at» := 200 }

/-- Without the primary run's entry, a pass writes the deferral but leaves all three stop counters unchanged. -/
example :
    let out := settlePass quietRepair
    out.effects = quietRepair.effects ∧
      doneTasks out.s.tasks = doneTasks quietRepair.s.tasks ∧
      verifyingWaits out.s.tasks = verifyingWaits quietRepair.s.tasks ∧
      (out.s.tasks.getD 0 default).wait = WaitCI ∧
      ((out.s.tasks.getD 0 default).ciFix.getD default).stepReport.body = "completed primary" := by
  decide +kernel

/-- Recording the primary run adds the ending effect. -/
example :
    let x := { quietRepair with s.runs := [gatedRun 1 Implementer "i"] }
    (settlePass x).effects.map (·.kind) = [EffectEndStep] := by
  decide +kernel

/-! ## A late review records its run when its row names a record -/

def lateRun (task role claim : String) : Run :=
  { (default : Run) with task, place := 1, role, claim, entry := 1, given := true }

def lateState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
  tasks := [
    { (default : Task) with
      id := "a", «at» := 1, state := TaskPassed, passedHead := "h1",
      line := [lineStep Implementing Implementer "i" true] },
    { (default : Task) with
      id := "d", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
      attestationTargets := some ["a"],
      line := [{ (lineStep Reviewing Reviewer "v") with attests := true }] }],
  runs := [lateRun "a" Implementer "i", lateRun "d" Reviewer "v"],
  rows := [{ (default : Row) with
    task := "d", place := 1, role := Reviewer,
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "fix" } }],
  evidence := [{ (default : Attestation) with
    task := "a", attester := "d", position := 1, entry := 1, verdict := VerdictFail }] }

def lateReport : Report := { (default : Report) with
  key := "reviewer-1", claim := "v", role := Reviewer, task := "d", generation := 3, serving := 3, entry := 1,
  commit := "h2", body := "{}", record := "rec", version := 1, session := "s" }

/-- A taken late review tells its inputs and, its row naming a record, reports its run's step; with
no record it reports nothing. -/
theorem late_review_reports_step :
    Taken lateState lateReport ∧ Case.current lateState lateReport = true ∧
    lateReviewReport lateState (Case.task lateState lateReport) (Case.row lateState lateReport)
      (Case.entry lateState lateReport) lateReport = true ∧
    (step lateState (NewReport 200 lateReport)).2.map (·.kind) =
      [EffectLateReview, EffectReportStep, EffectReadInputs, EffectJoin] ∧
    (step lateState (NewReport 200 { lateReport with record := "" })).2.map (·.kind) =
      [EffectLateReview, EffectReadInputs, EffectJoin] := by
  decide +kernel

/-! ## A report whose task gives its role no place completes that role's latest run -/

def rowState : State := { (default : State) with
  tasks := [{ (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, line := [lineStep Planning Planner "p"] }],
  runs := [{ (default : Run) with task := "b", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }] }

def rowReport : Report := { (default : Report) with task := "a", role := Reviewer }

/-- The completed row is the role's latest run (task `b`, place 1), not a row of task `a`. -/
theorem row_falls_back_to_latest_run :
    (Case.task rowState rowReport).id = "a" ∧ Case.place rowState rowReport = 0 ∧
    (Case.row rowState rowReport).task = "b" ∧ (Case.row rowState rowReport).place = 1 := by
  decide +kernel

/-! ## A retro that waits for its agent (`busy_entry_told_record_test.go`, `busy_reentry_hold_test.go`) -/

def busyRetroTask : Task := { (default : Task) with
  id := "a", «at» := 2, state := TaskRunning, retroHeldTold := ["SIGNOFF_CHILD_OPEN"],
  line := [lineStep Implementing Implementer "i" true, lineStep Retro Implementer "i", lineStep Merging Merger "m"] }

def busyRetroState : State := { (default : State) with
  issue := "L-7", generation := 3, owner := "L-1/architect",
  tasks := [busyRetroTask, { (default : Task) with
    id := "b", «at» := 1, state := TaskRunning, line := [lineStep Implementing Implementer "i" true] }] }

def busyRetroEntered : Stepping :=
  enter { s := busyRetroState, effects := [], «at» := 100 } busyRetroTask false default "" default

/-- The agent frees: task `b` is done, and with `child` open when it is given. -/
def busyRetroFreed (children : List OpenChild) : State :=
  { busyRetroEntered.s with
    tasks := busyRetroEntered.s.tasks.set 1 { busyRetroEntered.s.tasks.getD 1 default with state := TaskDone },
    openChildren := children }

def agentFree : Event := { (default : Event) with kind := EventAgentAvailable, «at» := 300, agentGeneration := 3 }

/-- A retro that waits for its agent starts a new run: its told record empties at the entry and stays
empty when the agent frees and the retro is owed. -/
theorem busy_retro_start_empties_told_record :
    (retroHoldOf busyRetroState busyRetroTask).2 = false ∧
    (busyRetroEntered.s.tasks.getD 0 default).wait = WaitAgent ∧
    (busyRetroEntered.s.tasks.getD 0 default).retroHeldTold = [] ∧
    busyRetroEntered.effects.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    let next := step (busyRetroFreed []) agentFree
    next.2.any (fun e => e.kind == EffectOweTask && e.owe.task == "a") = true ∧
    (next.1.tasks.getD 0 default).retroHeldTold = [] := by
  decide +kernel

/-- A child that opens while the retro waits for its agent holds the retro when the agent frees, and its
owner is told: nothing is owed. -/
theorem busy_retro_start_holds_for_open_child :
    let next := step (busyRetroFreed [{ (default : OpenChild) with key := "L-9", status := "todo" }]) agentFree
    next.2.any (fun e => e.kind == EffectOweTask && e.owe.task == "a") = false ∧
    next.2.any (fun e => e.kind == EffectNotice && e.notice.kind == NoticeRetroHeld) = true ∧
    (next.1.tasks.getD 0 default).state = TaskHeldForChildren := by
  decide +kernel

/-- info: 'Workflow.Witnesses.live_hold_keeps_record_and_obligations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms live_hold_keeps_record_and_obligations
/-- info: 'Workflow.Witnesses.held_pass_ends_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_pass_ends_run
/-- info: 'Workflow.Witnesses.late_review_reports_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_review_reports_step
/-- info: 'Workflow.Witnesses.row_falls_back_to_latest_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row_falls_back_to_latest_run
/-- info: 'Workflow.Witnesses.busy_retro_start_empties_told_record' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms busy_retro_start_empties_told_record
/-- info: 'Workflow.Witnesses.busy_retro_start_holds_for_open_child' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms busy_retro_start_holds_for_open_child

end Workflow.Witnesses
