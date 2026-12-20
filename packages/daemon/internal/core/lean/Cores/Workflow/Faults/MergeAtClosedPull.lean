import Cores.Workflow.MergerNoPullRules

/-!
# MergeAtClosedPull: the merger's report taken while the record holds no pull request leaves the merge with no move

ProgressProof's `cx_mergeAtClosedPull` and `fact_mergeAtClosedPull` (`ProgressCloseCx.lean:226-300` on
`infra-6532/progress` b66fed97), replayed on this copy's own step as a fact: its acts, then its close (`closeFact`:
`Settle`, then `AgentAvailable`). ClassifyB measured the stall SHARED:
`TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove` (origin/infra-6532/classify-merge-closed-pull
e7e63fbe) is red on #10082 0d2156a2 and on main 6ad3bb3e. LEGION's ruling of 2026-12-18 23:26Z is rule 16a
(`MergerNoPullRules`).

- `mergeOwed` (ProgressProof's state): task `m` of generation 3 stands at its merge, the only step of its line; the
  merger's run of entry 1 is open at place 1 and its row is not written, so its report is owed; the issue's pull request
  has no state: the record holds none.
- `reportToday`, `stepToday`: the plant, today's report. Rule 17 takes what rule 16a refuses, on the path
  `report_afterTaken` reads (`afterTaken`, then the settle of the attestations); every other report is the copy's.
- `route_today`: under the plant the merger's report is taken with no refusal (its key spent, its row completed at 200),
  and the fact leaves `m` running at its merge with no wait, no report owed and a pull request with no state, so no
  merged event can name it; the close changes nothing (ProgressProof's `mergeAtRest_close`): no next move.
- `route`: under the copy the same report is refused 409 MERGE_NO_PULL_REQUEST, the state as it was but for the
  allocator, its key unspent, and the fact leaves `m` at its merge with its merger's report owed (`ReportOwed`, M3).
- `control`: with the pull request known (open at `hp`) rule 16a does not hold, and the plant and the copy take the same
  report alike. `control_again`: after the refusal, once the record holds the open pull request, the same report under
  the same key is taken: the merger reports again.
- `refutes`: `merger_no_pull_refused_step` refuses the plant.
-/

namespace Workflow.Faults.MergeAtClosedPull

open Workflow Workflow.MergerNoPullRules

/-- The close of a fact: `Settle`, then `AgentAvailable` at the issue's generation. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

/-! ## The plant: today's report -/

/-- Today's report: rule 17 takes what rule 16a refuses (`afterTaken`, the path `report_afterTaken` reads for a taken
report), and every other report is the copy's. -/
def reportToday (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if MergeNoPull s r then report.settleStep (afterTaken s t r) else report s t r

/-- The copy's `step` with today's report. -/
def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportToday s e.«at» e.report else step s e

/-! ## ProgressProof's state (`ProgressCloseCx.lean:226-253` at b66fed97) -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` stands at its merge, the only step of its line. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- Before the merger reports: its run open, its row not written, the issue's pull request with no state. -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp" },
    runs := [mergerRun], openRuns := [mergerOpenRun] }

/-- The merger's completion of `m`'s merge, entry 1 of generation 3, at `hp`. -/
def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", record := "rec", version := 1, session := "s" }

def e1 : Event := NewReport 200 mergerReport

/-- The fact under the plant: the merger's report at 200, then the close at 300. -/
def today1 : State := closeFact (stepToday mergeOwed e1).1 300

/-- The fact under the copy. -/
def copy1 : State := closeFact (step mergeOwed e1).1 300

/-- Rule 16a's case holds of the merger's report at `mergeOwed`. -/
theorem case_holds : MergeNoPull mergeOwed mergerReport := by decide +kernel

/-! ## The routes -/

/-- **The stall, as the plant reaches it** (ProgressProof's `fact_mergeAtClosedPull`): the report is taken with no
refusal, its key spent and the merger's row completed at 200; the fact leaves `m` running at its merge with no wait,
its run open, no report owed and the pull request with no state; and the close changes nothing. -/
theorem route_today :
    (stepToday mergeOwed e1).2.any (fun f => f.kind == EffectRefuse) = false ∧
      (appliedOf (stepToday mergeOwed e1).1.applied "merger-1").2 = true ∧
      (rowAt today1.rows "m" 1 Merger).completed = 200 ∧ today1.tasks = [mergeTask] ∧
      today1.openRuns = [mergerOpenRun] ∧ today1.pullRequest.state = "" ∧ ¬ ReportOwed today1 mergeTask ∧
      closeFact today1 300 = today1 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route under the copy**: the report is refused 409 MERGE_NO_PULL_REQUEST, the state as it was but for the
allocator; after the close the key is unspent, `m` stands at its merge and its merger's report is owed (M3). -/
theorem route :
    (step mergeOwed e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "MERGE_NO_PULL_REQUEST")] ∧
      (step mergeOwed e1).1 = { mergeOwed with lastEffect := 3 } ∧
      (appliedOf copy1.applied "merger-1").2 = false ∧ copy1.tasks = [mergeTask] ∧ ReportOwed copy1 mergeTask := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The controls -/

/-- `mergeOwed` with the issue's pull request open at `hp`. -/
def pullOpen : State :=
  { mergeOwed with pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp" } }

/-- **Control**: with the pull request known rule 16a does not hold, and the plant and the copy take the same report
alike: its key spent, the merger's row completed, no refusal. -/
theorem control :
    ¬ MergeNoPull pullOpen mergerReport ∧ stepToday pullOpen e1 = step pullOpen e1 ∧
      (appliedOf (step pullOpen e1).1.applied "merger-1").2 = true ∧
      (rowAt (step pullOpen e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step pullOpen e1).2.any (fun f => f.kind == EffectRefuse) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The refused state once the record holds the merger's open pull request at `hp`. -/
def again : State :=
  { (step mergeOwed e1).1 with pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp" } }

/-- **Control, the report again**: after the refusal, once the record holds the open pull request, the same report under
the same key is taken: its key spent, the merger's row completed, no refusal. -/
theorem control_again :
    (appliedOf (step again e1).1.applied "merger-1").2 = true ∧
      (rowAt (step again e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step again e1).2.any (fun f => f.kind == EffectRefuse) = false := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- Rule 16a refuses the plant: at `mergeOwed` the merger's report is in rule 16a's case, and the plant spends its key,
where rule 16a leaves the state as it was but for the allocator. -/
theorem refutes : ¬ MergerNoPullRefused stepToday := by
  intro h
  have hr := h mergeOwed e1 rfl case_holds
  have ha := congrArg State.applied hr.1
  have hs := route_today.2.1
  rw [ha] at hs
  exact absurd hs (by decide +kernel)

/-- info: 'Workflow.Faults.MergeAtClosedPull.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.MergeAtClosedPull.route_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_today
/-- info: 'Workflow.Faults.MergeAtClosedPull.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.MergeAtClosedPull.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeAtClosedPull.control_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_again
/-- info: 'Workflow.Faults.MergeAtClosedPull.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergeAtClosedPull
