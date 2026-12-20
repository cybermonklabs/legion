import Cores.Workflow.MergerNoPullRules
import Cores.Workflow.ProgressStalls

/-!
# MergeAtClosedPull: the merger's report taken while the record holds no pull request of the task leaves the merge with
no move

ProgressProof's `cx_mergeAtClosedPull` and `fact_mergeAtClosedPull` (`ProgressCloseCx.lean:226-300` on
`infra-6532/progress` b66fed97), replayed on this copy's own step as a fact: its acts, then its close. ClassifyB
measured the stall SHARED: `TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove`
(origin/infra-6532/classify-merge-closed-pull e7e63fbe) is red on #10082 0d2156a2 and on main 6ad3bb3e. LEGION's ruling
of 2026-12-18 23:26Z is rule 16a (`MergerNoPullRules`), read on the merging task's own pull request (2026-12-20): an
issue with several merges can hold another task's pull request as its own.

- `mergeOwed` (ProgressProof's state): task `m` of generation 3 stands at its merge, the only step of its line; the
  merger's run of entry 1 is open at place 1 and its row is not written, so its report is owed; the record holds no
  pull request at all. `mergeOwedOther`: the same, but the state's pull request is #9, open, not `m`'s own.
- `reportToday`, `stepToday`: the plant, #10082's report. Rule 17 takes what rule 16a refuses, on the path
  `report_afterTaken` reads (`afterTaken`, then the settle of the attestations); every other report is the copy's.
- `today_stalls`, `other_today_stalls`: from each state the plant's fact meets the fact's contract and leaves `m` idle
  at its merge, its report taken, its own pull request neither open, merged nor closed (`Close.MergeAtClosedPull`),
  with no next move whatever notices reach: the stall #10082 left (on `mergeOwed` formerly
  `Progress.Stalls.mergeAtClosedPull_stalls`).
- `route`, `route_other`: under the copy the same report is refused 409 MERGE_NO_PULL_REQUEST, the state as it was but
  for the allocator, and the copy's fact leaves `m`'s merger's report owed, its next move (M3).
- `control`: with `m`'s own pull request open at `hp` rule 16a does not hold, and the plant and the copy take the same
  report alike. `control_again`: after the refusal, once the record holds `m`'s open pull request, the same report under
  the same key is taken: the merger reports again.
- `refutes`, `refutes_other`: `merger_no_pull_refused_step` refuses the plant at each state.
-/

namespace Workflow.Faults.MergeAtClosedPull

open Workflow Workflow.MergerNoPullRules

/-! ## The plant: #10082's report -/

/-- #10082's report: rule 17 takes what rule 16a refuses (`afterTaken`, the path `report_afterTaken` reads for a taken
report), and every other report is the copy's. -/
def reportToday (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if MergeNoPull s r then report.settleStep (afterTaken s t r) else report s t r

/-- The copy's `step` with #10082's report. -/
def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportToday s e.«at» e.report else step s e

/-! ## The states (ProgressProof's, `ProgressCloseCx.lean:226-253` at b66fed97, and its variant) -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` stands at its merge, the only step of its line, with no pull request of its own. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- Before the merger reports: its run open, its row not written, the record with no pull request. -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp" },
    runs := [mergerRun], openRuns := [mergerOpenRun] }

/-- `mergeOwed` where the state's pull request is #9, open at `hx`, which is not `m`'s own. -/
def mergeOwedOther : State :=
  { mergeOwed with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hx", repo := "o/r", number := 9 } }

/-- The merger's completion of `m`'s merge, entry 1 of generation 3, at `hp`. -/
def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", record := "rec", version := 1, session := "s" }

def e1 : Event := NewReport 200 mergerReport

/-- The fact: the merger's report at 200, then the close at 300 with no engine acts. -/
def stallFact : List Progress.Act := [.event e1]

/-- Rule 16a's case holds of the merger's report at each state: `m` holds no pull request of its own. -/
theorem case_holds : MergeNoPull mergeOwed mergerReport ∧ MergeNoPull mergeOwedOther mergerReport := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## The stalls the plant leaves -/

/-- **The plant stalls with no pull request at all**: from `mergeOwed`, where `m`'s merger's report is owed, the plant's
fact meets the fact's contract and leaves `m` in `Close.MergeAtClosedPull` with no next move whatever notices reach. -/
theorem today_stalls :
    Progress.FactActs stepToday 300 [] [] mergeOwed [] stallFact ∧
      Progress.Close.MergeAtClosedPull (Progress.factOf stepToday mergeOwed stallFact 300 [] []) mergeTask ∧
      ∀ reaches, ¬ Progress.NextMove reaches (Progress.factOf stepToday mergeOwed stallFact 300 [] []) mergeTask := by
  refine ⟨?_, by decide +kernel, fun _ => Progress.Stalls.idle_merge_no_move (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)⟩
  simp only [stallFact, Progress.FactActs, Progress.ActsOK, Progress.CloseOK]
  decide +kernel

/-- **The plant stalls with another task's pull request open**: from `mergeOwedOther` the same. -/
theorem other_today_stalls :
    Progress.FactActs stepToday 300 [] [] mergeOwedOther [] stallFact ∧
      Progress.Close.MergeAtClosedPull (Progress.factOf stepToday mergeOwedOther stallFact 300 [] []) mergeTask ∧
      ∀ reaches,
        ¬ Progress.NextMove reaches (Progress.factOf stepToday mergeOwedOther stallFact 300 [] []) mergeTask := by
  refine ⟨?_, by decide +kernel, fun _ => Progress.Stalls.idle_merge_no_move (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)⟩
  simp only [stallFact, Progress.FactActs, Progress.ActsOK, Progress.CloseOK]
  decide +kernel

/-! ## The routes under the copy -/

/-- **The copy with no pull request at all**: the report is refused 409 MERGE_NO_PULL_REQUEST, the state as it was but
for the allocator, and after the fact `m`'s merger's report is owed (M3), its next move. -/
theorem route :
    (step mergeOwed e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "MERGE_NO_PULL_REQUEST")] ∧
      (step mergeOwed e1).1 = { mergeOwed with lastEffect := 3 } ∧
      Progress.NextMove (fun _ => True) (Progress.factOf step mergeOwed stallFact 300 [] []) mergeTask := by
  refine ⟨by decide +kernel, by decide +kernel, Progress.NextMove.report (by decide +kernel) (by decide +kernel)⟩

/-- **The copy with another task's pull request open**: the same. -/
theorem route_other :
    (step mergeOwedOther e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "MERGE_NO_PULL_REQUEST")] ∧
      (step mergeOwedOther e1).1 = { mergeOwedOther with lastEffect := 3 } ∧
      Progress.NextMove (fun _ => True) (Progress.factOf step mergeOwedOther stallFact 300 [] []) mergeTask := by
  refine ⟨by decide +kernel, by decide +kernel, Progress.NextMove.report (by decide +kernel) (by decide +kernel)⟩

/-! ## The controls -/

/-- `m` with its own pull request open at `hp`, the issue's pull request. -/
def ownOpen (s : State) : State :=
  { s with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp" },
    tasks := [{ mergeTask with pullState := PullRequestOpen, pullHead := "hp" }] }

/-- **Control**: with `m`'s own pull request open rule 16a does not hold, and the plant and the copy take the same
report alike: its key spent, the merger's row completed, no refusal. -/
theorem control :
    ¬ MergeNoPull (ownOpen mergeOwed) mergerReport ∧ stepToday (ownOpen mergeOwed) e1 = step (ownOpen mergeOwed) e1 ∧
      (appliedOf (step (ownOpen mergeOwed) e1).1.applied "merger-1").2 = true ∧
      (rowAt (step (ownOpen mergeOwed) e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step (ownOpen mergeOwed) e1).2.any (fun f => f.kind == EffectRefuse) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Control, the report again**: after the refusal, once the record holds `m`'s open pull request, the same report
under the same key is taken: its key spent, the merger's row completed, no refusal. -/
theorem control_again :
    (appliedOf (step (ownOpen (step mergeOwed e1).1) e1).1.applied "merger-1").2 = true ∧
      (rowAt (step (ownOpen (step mergeOwed e1).1) e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step (ownOpen (step mergeOwed e1).1) e1).2.any (fun f => f.kind == EffectRefuse) = false := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- Rule 16a refuses the plant with no pull request at all: the plant spends the report's key, where rule 16a leaves
the state as it was but for the allocator. -/
theorem refutes : ¬ MergerNoPullRefused stepToday := by
  intro h
  have hr := h mergeOwed e1 rfl case_holds.1
  have ha := congrArg State.applied hr.1
  have hs : (appliedOf (stepToday mergeOwed e1).1.applied "merger-1").2 = true := by decide +kernel
  rw [ha] at hs
  exact absurd hs (by decide +kernel)

/-- Rule 16a refuses the plant with another task's pull request open. -/
theorem refutes_other : ¬ MergerNoPullRefused stepToday := by
  intro h
  have hr := h mergeOwedOther e1 rfl case_holds.2
  have ha := congrArg State.applied hr.1
  have hs : (appliedOf (stepToday mergeOwedOther e1).1.applied "merger-1").2 = true := by decide +kernel
  rw [ha] at hs
  exact absurd hs (by decide +kernel)

/-- info: 'Workflow.Faults.MergeAtClosedPull.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.MergeAtClosedPull.today_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_stalls
/--
info: 'Workflow.Faults.MergeAtClosedPull.other_today_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms other_today_stalls
/-- info: 'Workflow.Faults.MergeAtClosedPull.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.MergeAtClosedPull.route_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_other
/-- info: 'Workflow.Faults.MergeAtClosedPull.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeAtClosedPull.control_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_again
/-- info: 'Workflow.Faults.MergeAtClosedPull.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeAtClosedPull.refutes_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_other

end Workflow.Faults.MergeAtClosedPull
