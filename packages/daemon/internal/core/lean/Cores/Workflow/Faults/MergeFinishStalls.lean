import Cores.Workflow.Proofs
import Cores.Workflow.ProgressStalls
import Cores.Workflow.MergeDoneStep

/-!
# MergeFinishStalls: the merger's report of a merge with nothing to merge, taken with nothing finishing

R13: Legion runs a merge for each task that merges. Before the merge's finish (LEGION 2026-12-20 17:31Z), the copy took
the merger's report of a task at its merge that holds no pull request of its own, where no link holds the issue's
close and none closed unmerged, and moved nothing: the task stood idle at its merge, its report taken
(`Close.MergeAtClosedPull`), and no case of `NextMove` read it (ClassifyB's
`TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove`, origin/infra-6532/classify-merge-closed-pull e7e63fbe).
The copy now finishes that merge where the task's branch read clear (`settleMergeFinish`): the task is verifying and
the runner takes the merge (`finish_merge`). A `Settle` judges the finish again (`settleMergeFinishes`), so a finish a
hold kept back is made once the hold clears (`Faults/MergeFinishSettle.lean`), and a branch with no clear read is read
first (`Faults/MergeFinishRead.lean`).

- `reportToday`, `settleToday`, `stepToday`: the plant, the copy before the finish. Where the report is valid and
  finishes a merge (`FinishesMerge`), it answers with rule 17's writes and nothing finishing (`afterTaken`'s path with
  no finish: the read, then the rating, then the settle); a `Settle` runs the passes before the merges' finishes; every
  other event is the copy's.
- `today_stalls`: from `Stalls.mergeOwed` the plant's fact meets the fact's contract and leaves `m` in
  `MergeAtClosedPull` with no next move whatever notices reach: the stall this configuration was.
- `copy_finishes`: the copy's answer makes `m` verifying and tells the runner to take its merge, named by no pull
  request.
- `refutes`: R9's finish clause refutes the plant (`ValidReportAdvancesOn.finish`).
- Controls, each the same report where the merge does not finish, plant and copy alike, `m` left running: `ownOpen`
  (`m`'s own pull request open), `linkHeld` (a link holds the close) and `linkClosed` (a linked pull request closed
  unmerged).
- `linked_finishes`: the merge of the one pull request the issue links finishes `m`'s merge once the merger's report
  was taken, named by that pull request. `off_branch_finishes_nothing`: its merge into another issue's branch, no merge
  of the issue (LEGION 2026-12-20 19:24Z), finishes nothing; its merge to main, the control, finishes.
- 7a(2) in LEGION's three cases (`DoneKept.WorkOnMain`, 2026-12-20 18:50Z), each over the issue's link set the
  loader reads: `none_linked_on_main` (no pull request of its own and no link: case (iii), `NothingLinked`),
  `all_merged_on_main` (the one link merged onto the base: case (ii), `AllLinksMerged`), and the plant
  `finishesClosed`, a finish though a linked pull request closed unmerged, which meets none of the three and which
  7a(2) refutes (`closed_refuted`). `Faults/MergeFinishOldSplit.lean` plants a finish though an unread link holds the
  close.
-/

namespace Workflow.Faults.MergeFinishStalls

open Workflow DoneKept Progress.Stalls

/-! ## The plant: the report taken with nothing finishing -/

def reportToday (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if Valid s r ∧ FinishesMerge s t r then report.settleStep (readStep s t r (rateStep s t r (takenSt s t r)))
  else report s t r

/-- The copy's `settle` before the merges' finishes: its first five passes. -/
def settleToday (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportToday s e.«at» e.report
  else if e.kind = EventSettle then settleToday s e.«at»
  else step s e

def e1 : Event := NewReport 200 mergerReport

theorem case_holds :
    Valid mergeOwed mergerReport ∧ FinishesMerge mergeOwed 200 mergerReport ∧ mergeOwed.attests = false :=
  by decide +kernel

/-- **The plant stalls**: from `mergeOwed`, where `m`'s merger's report is owed, the plant's fact meets the fact's
contract and leaves `m` idle at its merge, its report taken, with no next move whatever notices reach. -/
theorem today_stalls :
    Progress.FactActs stepToday 300 [] [] mergeOwed [] mergeFact ∧
      Progress.Close.MergeAtClosedPull (Progress.factOf stepToday mergeOwed mergeFact 300 [] []) mergeTask ∧
      ∀ reaches, ¬ Progress.NextMove reaches (Progress.factOf stepToday mergeOwed mergeFact 300 [] []) mergeTask := by
  refine ⟨?_, by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)⟩
  simp only [mergeFact, Progress.FactActs, Progress.ActsOK, Progress.CloseOK]
  decide +kernel

/-- **The copy finishes the merge**: `m` verifying, the merger's row completed, and the runner told to take `m`'s
merge at its place, named by no pull request. -/
theorem copy_finishes :
    ((step mergeOwed e1).1.tasks.getD 0 default).state = TaskVerifying ∧
      (rowAt (step mergeOwed e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step mergeOwed e1).2.any (fun f => f.kind == EffectFinishMerge && f.step.task == "m" && f.step.place == 1 &&
        f.merge.repo == "" && f.merge.number == 0) = true := by
  decide +kernel

/-- **R9 refutes the plant**: its answer leaves `m` running where the finish clause makes it verifying. -/
theorem refutes : ¬ ValidReportAdvances stepToday := by
  intro h
  obtain ⟨hv, hf, ha⟩ := case_holds
  have hc := (ValidReportAdvancesOn.finish (h.at mergeOwed 200 mergerReport) hv hf).1 ha
  exact absurd hc.2.2.2.1 (by decide +kernel)

/-! ## The controls: the same report where the merge does not finish -/

/-- `m` with its own pull request open at `hp`. -/
def ownOpen : State :=
  { mergeOwed with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp" },
    tasks := [{ mergeTask with pullState := PullRequestOpen, pullHead := "hp" }] }

/-- A link of the issue's set holds its close. -/
def linkHeld : State := { mergeOwed with closeHeld := true }

/-- The pull request the issue links, `o/r#5`, in state `state`. -/
def link (state : String) : PullRequest :=
  { (default : PullRequest) with state, head := "h5", repo := "o/r", number := 5 }

/-- The one linked pull request closed unmerged. -/
def linkClosed : State := { mergeOwed with linked := [link PullRequestClosed], linkedClosed := true }

/-- **Controls**: at each state the report finishes no merge, the plant answers as the copy, and the copy takes the
report with `m` left running at its merge. -/
theorem controls :
    (¬ FinishesMerge ownOpen 200 mergerReport ∧ stepToday ownOpen e1 = step ownOpen e1 ∧
      ((step ownOpen e1).1.tasks.getD 0 default).state = TaskRunning ∧
      (rowAt (step ownOpen e1).1.rows "m" 1 Merger).completed = 200) ∧
    (¬ FinishesMerge linkHeld 200 mergerReport ∧ stepToday linkHeld e1 = step linkHeld e1 ∧
      ((step linkHeld e1).1.tasks.getD 0 default).state = TaskRunning ∧
      (rowAt (step linkHeld e1).1.rows "m" 1 Merger).completed = 200) ∧
    (¬ FinishesMerge linkClosed 200 mergerReport ∧ stepToday linkClosed e1 = step linkClosed e1 ∧
      ((step linkClosed e1).1.tasks.getD 0 default).state = TaskRunning ∧
      (rowAt (step linkClosed e1).1.rows "m" 1 Merger).completed = 200) := by
  refine ⟨⟨?_, ?_, ?_, ?_⟩, ⟨?_, ?_, ?_, ?_⟩, ⟨?_, ?_, ?_, ?_⟩⟩ <;> decide +kernel

/-! ## The merge of a linked pull request -/

/-- `m` stands at its merge, its merger's report taken while `o/r#5` was open; the loader gives the state at #5's
merge: #5 merged, no link holding the close. -/
def linkMerged : State := { (step { mergeOwed with linked := [link PullRequestOpen], closeHeld := true } e1).1 with
  linked := [link PullRequestMerged], closeHeld := false }

def linkMerge : Event :=
  NewPullRequest 300 { task := "m", pullRequest := link PullRequestMerged, own := false, tells := false }

/-- **The linked merge finishes the merge**: `m` running at its merge before, verifying after, the runner told to
take `m`'s merge named by #5. -/
theorem linked_finishes :
    (linkMerged.tasks.getD 0 default).state = TaskRunning ∧
      ((step linkMerged linkMerge).1.tasks.getD 0 default).state = TaskVerifying ∧
      (step linkMerged linkMerge).2.any (fun f => f.kind == EffectFinishMerge && f.step.task == "m" &&
        f.merge.repo == "o/r" && f.merge.number == 5) = true := by
  decide +kernel

/-- `m` at its merge, its merger's report taken, the issue linking nothing: nothing else is left to merge. -/
def noLinks : State := { linkMerged with linked := [] }

/-- `o/r#5` merged into another issue's branch, which is no merge of the issue (LEGION 2026-12-20 19:24Z). -/
def offMerge : Event :=
  NewPullRequest 300
    { task := "m", pullRequest := { link PullRequestMerged with mergedIntoIssueBase := true }, own := false,
      tells := false }

/-- **A linked merge into another issue's branch finishes nothing**: where nothing else is left to merge, the event
leaves the state as it was and tells nothing; the control, the same pull request's merge to main, finishes `m`'s merge
(Go's sequence "a linked pull request's merge into another issue's branch at the merge of a task with nothing else
left to merge finishes nothing", `step_merger_test.go`). -/
theorem off_branch_finishes_nothing :
    mergeFinishes noLinks (noLinks.tasks.getD 0 default) = true ∧ step noLinks offMerge = (noLinks, []) ∧
      ((step noLinks linkMerge).1.tasks.getD 0 default).state = TaskVerifying := by
  decide +kernel

/-! ## 7a(2) in LEGION's three cases -/

/-- **(iii)**: the finish of `m`, with no pull request of its own and no link, meets 7a(2) by case (iii). -/
theorem none_linked_on_main :
    LinkContract mergeOwed [] ∧ NothingLinked mergeOwed [] ((step mergeOwed e1).1.tasks.getD 0 default) := by
  decide +kernel

/-- `linkMerged` as the loader gives it: #5, the issue's one link, merged onto the base sets `linkedMerged`. -/
def linkMergedLoaded : State := { linkMerged with linkedMerged := true }

/-- **(ii)**: the finish of `m` at the merge of the one linked pull request meets 7a(2) by case (ii). -/
theorem all_merged_on_main :
    LinkContract linkMergedLoaded [.mergedOnBase] ∧
      AllLinksMerged linkMergedLoaded [.mergedOnBase] ((step linkMergedLoaded linkMerge).1.tasks.getD 0 default) := by
  decide +kernel

/-- The plant's answer: the copy's finish as if `o/r#5` had not closed, `LinkedClosed` as the loader gave it. -/
def closedOut : State × List Effect :=
  let o := step { linkClosed with linkedClosed := false } e1
  ({ o.1 with linkedClosed := true }, o.2)

/-- The plant: a finish though a linked pull request closed unmerged. -/
def finishesClosed (s : State) (e : Event) : State × List Effect :=
  if s = linkClosed ∧ e = e1 then closedOut else step s e

theorem closed_at : finishesClosed linkClosed e1 = closedOut := by
  simp only [finishesClosed, and_self, ↓reduceIte]

/-- The plant fires: `m` merges, runs in the input and is verifying in the output, while its work meets none of
the three cases: no pull request of its own, and its one linked pull request closed unmerged. -/
theorem closed_fires :
    Rows.Contract linkClosed ∧ MergeContract linkClosed ∧ LinkContract linkClosed [.closed] ∧
    (closedOut.1.tasks.getD 0 default) ∈ closedOut.1.tasks ∧
    merges (closedOut.1.tasks.getD 0 default) = true ∧ isDone (closedOut.1.tasks.getD 0 default) = true ∧
    (∀ U ∈ linkClosed.tasks, U.id = (closedOut.1.tasks.getD 0 default).id → isDone U = false) ∧
    ¬ WorkOnMain linkClosed [.closed] (closedOut.1.tasks.getD 0 default) := by
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, ?_⟩
  decide +kernel

theorem closed_refuted : ¬ MergingDoneOnMain finishesClosed := by
  intro h
  obtain ⟨hc, hm, hL, hmem, hg, hd, hU, hoff⟩ := closed_fires
  exact hoff (h linkClosed e1 [.closed] hc hm hL _ (by rw [closed_at]; exact hmem) hg hd hU)

/-- info: 'Workflow.Faults.MergeFinishStalls.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.MergeFinishStalls.today_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_stalls
/-- info: 'Workflow.Faults.MergeFinishStalls.copy_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_finishes
/-- info: 'Workflow.Faults.MergeFinishStalls.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeFinishStalls.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.MergeFinishStalls.linked_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms linked_finishes
/--
info: 'Workflow.Faults.MergeFinishStalls.none_linked_on_main' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms none_linked_on_main
/--
info: 'Workflow.Faults.MergeFinishStalls.all_merged_on_main' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms all_merged_on_main
/-- info: 'Workflow.Faults.MergeFinishStalls.closed_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_fires
/-- info: 'Workflow.Faults.MergeFinishStalls.closed_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_refuted

end Workflow.Faults.MergeFinishStalls
