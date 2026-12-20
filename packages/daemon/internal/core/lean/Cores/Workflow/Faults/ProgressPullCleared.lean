import Cores.Workflow.Faults.ProgressTreeClearStall
import Cores.Workflow.ProgressCloseCx
import Cores.Workflow.ProgressKeptAll

/-!
# ProgressPullCleared: the routes that emptied the pull request of a merge whose merger reported

INFRA-6532. With `PullKept` among the invariants every fact keeps (`KeptAll`, `ProgressKeptAll.lean`: a task that runs
at its merge whose merger's row is completed stands on a recorded pull request), the close's exclusion
`mergeAtClosedPull` holds of every state a fact leaves, and the guarantee no longer states it
(`Close.StatedExcluded`). The routes that reached it were the copy's before two rulings; each is planted here, refuting
the registered guarantee with one fact from a state that keeps the invariant and `KeptAll` (`before_keptAll`,
`closed_keptAll`), the plant's write among the engine's writes (`FactKeepsProgressExcludedWith W Contract K L step`,
`ProgressReadmitOwes.lean`, for every `K` and `L` the start and the fact meet):

- `gitHub_refutes`: GitHub's write emptying the unmerged pull request of a task at its merge after its merger's report
  was taken (ProgressProof's `Cx.fact_mergeAtClosedPull`), before the own-row rule (LEGION 2026-12-19 05:29:34Z):
  `EngineWrite.gitHub` without `GitHubKeepsOwn` (`OldGitHubOwn`). Control: `gitHub_control`, the engine's write asks
  `GitHubKeepsOwn`, which this write breaks.
- `clear_refutes`: a member's clear before LEGION's ruling of 2026-12-19 09:35:20Z (`OldTreeClear`,
  `ProgressTreeClearStall.lean`), which deleted the closed pull request of a task at its merge and kept the rows'
  completion, after the merger's report was taken while the pull request was open (ProgressProof's `treeClear_reaches`).
  Control: `clear_control`, the engine's clear keeps the own pull request of a task standing at its merge
  (`ClearedPulls`) and resets the rows' completion (`ClearedRows`), so it refuses this write.
- `restart_refutes`: the same clear, then the merger's start the promotion queues: its `SettleStart`, which ends the
  place's open run (`runOver`'s restart, `Step.lean:947`), and the start (`EngineWrite.startRun`, which writes no first
  row where a row of its key stands, ProgressProof's Probe2): the task is again idle at its merge with its report taken
  and no pull request. Control: `clear_control`.

In each the result holds the two configurations the guarantee still states (`stated_excluded`) and `m` has no next
move: idle at its merge, its report taken, its pull request neither open, nor merged, nor closed.
-/

namespace Workflow.Faults.ProgressPullCleared

open Workflow Workflow.Progress
open Workflow.Faults.ProgressReadmitOwes (ActsOKWith FactActsWith InvWith FactKeepsProgressExcludedWith
  not_finishedAttesterUncovered)
open Workflow.Faults.ProgressTreeClearStall (OldTreeClear OldClearedRows OldClearedPulls OldTaskPullCleared)

/-- Unfold the parts of a statement that carry no `Decidable` instance, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  try unfold IdsPositive
  try unfold ClearedRows
  try unfold ClearedPulls
  try unfold PullCleared
  try unfold TaskPullCleared
  try unfold StartRows
  repeat' apply And.intro
  all_goals decide +kernel))

instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-! ## The fixtures: a merge at place 2, after its implementation -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- Task `m` runs idle at its merge, place 2 of its line, after its implementation. -/
def mergeTask : Task :=
  { (default : Task) with id := "m", line := [implStep, mergeStep], «at» := 2, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 2, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 2, role := Merger, claim := "m", entry := 1 }

/-- Before the merger reports: its report is owed (M3); the issue's own pull request is open at `hp`. -/
def mergeOwedOpen : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp", state := PullRequestOpen },
    runs := [mergerRun], openRuns := [mergerOpenRun] }

/-- The merger's completion of `m`'s merge, entry 1 of generation 3, at the pull request's head. -/
def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", write := WriteWritten, record := "rec", version := 1, session := "s" }

/-- The merger's report taken: its row completed at 200. -/
def mergeTaken : State := (step mergeOwedOpen (NewReport 200 mergerReport)).1

theorem before_inv : Inv mergeOwedOpen := by
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- `mergeOwedOpen` keeps every invariant of the evidence and the plan (`KeptAll`), `PullKept` among them: its pull
request is open. -/
theorem before_keptAll : Progress.KeptAll mergeOwedOpen := by decide +kernel

/-- The report is taken, the merger's row completed. -/
theorem report_taken : (rowAt mergeTaken.rows "m" 2 Merger).completed = 200 := by decide +kernel

/-! ## GitHub's write emptying the pull request, before the own-row rule -/

/-- GitHub's write as `EngineWrite.gitHub` took it before LEGION's ruling of 2026-12-19 05:29:34Z: without
`GitHubKeepsOwn`. -/
def OldGitHubOwn (s s' : State) (Q R : List (String × Int64)) : Prop :=
  KeepsBranchMerge s s' ∧ GitHubWrite s s' ∧ Q = mergeTakes s s'.pullRequest ∧ R = []

/-- The engine's writes with that GitHub write. -/
def PlantedGitHub (s s' : State) (Q R : List (String × Int64)) : Prop :=
  EngineWrite s s' Q R ∨ OldGitHubOwn s s' Q R

/-- GitHub's write that empties the issue's unmerged pull request. -/
def pullCleared (s : State) : State := { s with pullRequest := default }

theorem old_gitHub_admits : OldGitHubOwn mergeTaken (pullCleared mergeTaken) [] [] :=
  ⟨fun _ h _ => absurd h (by decide +kernel),
    ⟨fun h => absurd h.1 (by decide +kernel), fun _ _ _ => rfl, rfl, fun _ _ => ⟨rfl, id⟩, rfl⟩,
    by decide +kernel, rfl⟩

def gitHubActs : List Act := [.event (NewReport 200 mergerReport), .write (pullCleared mergeTaken)]

/-- The state the GitHub fact leaves. -/
def gitHubPlanted : State := factOf step mergeOwedOpen gitHubActs 300 [] []

theorem gitHub_acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W mergeTaken (pullCleared mergeTaken) [] []) :
    FactActsWith W Contract step 300 [] [] mergeOwedOpen [] gitHubActs := by
  simp only [gitHubActs, FactActsWith, ActsOKWith, Progress.CloseOK, ActsOK, true_and]
  refine ⟨by decide +kernel, by kdecide, ?_⟩
  refine ⟨[], [], ?_, ?_⟩
  · have he : (step mergeOwedOpen (NewReport 200 mergerReport)).1 = mergeTaken := rfl
    rw [he]
    exact hW
  · repeat' apply And.intro
    all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- **`m` has no next move after the GitHub fact**: idle at its merge, its report taken, no pull request. -/
theorem gitHub_stuck : ¬ Progressing (fun _ => True) gitHubPlanted :=
  Close.Cx.not_progressing_of (t := gitHubPlanted.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
    (Close.Cx.idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

theorem gitHub_stated : Close.StatedExcluded gitHubPlanted :=
  ⟨not_finishedAttesterUncovered (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **GitHub's write without the own-row rule refutes the guarantee**, over every write relation that admits it. -/
theorem gitHub_refutes_of (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W mergeTaken (pullCleared mergeTaken) [] []) (K : State → Prop) (hK : K mergeOwedOpen)
    (L : State → List Act → Core.Time → List Act → List Act → Prop) (hL : L mergeOwedOpen gitHubActs 300 [] []) :
    ¬ FactKeepsProgressExcludedWith W Contract K L step := fun h =>
  gitHub_stuck ((h (fun _ => True) mergeOwedOpen gitHubActs 300 [] [] before_inv hK (gitHub_acts_ok W hW) hL).2
    gitHub_stated (fun _ _ _ => trivial))

/-- **The plant refutes the guarantee**: the engine's writes with GitHub's write before the own-row rule, for every
invariant of the evidence `mergeOwedOpen` keeps (`KeptAll`, `before_keptAll`) and every loads condition the fact
meets. -/
theorem gitHub_refutes (K : State → Prop) (hK : K mergeOwedOpen)
    (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L mergeOwedOpen gitHubActs 300 [] []) : ¬ FactKeepsProgressExcludedWith PlantedGitHub Contract K L step :=
  gitHub_refutes_of PlantedGitHub (Or.inr old_gitHub_admits) K hK L hL

/-- **Control**: the engine's GitHub write keeps the own pull request of a task at its merge (`GitHubKeepsOwn`), which
this write breaks. -/
theorem gitHub_control : ¬ GitHubKeepsOwn mergeTaken (pullCleared mergeTaken) := by decide +kernel

/-! ## A member's clear before LEGION's ruling of 2026-12-19 09:35:20Z -/

/-- The merger's report taken while the pull request was open, then the pull request closed: M7's close notice. -/
def takenClosed : State :=
  { mergeTaken with pullRequest := { mergeTaken.pullRequest with state := PullRequestClosed } }

def clearRow (w : Row) : Row :=
  { w with commit := "", verdict := "", summary := "", record := "", version := 0, report := "", session := "",
           decision := default, reviewedHead := "", reviews := [] }

/-- The old clear: the closed pull request deleted, the rows cleared but their completion, each run not given. -/
def treeCleared : State :=
  { takenClosed with rows := takenClosed.rows.map clearRow, pullRequest := default,
                     runs := takenClosed.runs.map fun r => { r with given := false } }

/-- The engine's writes with the old clear. -/
def PlantedClear (s s' : State) (Q R : List (String × Int64)) : Prop :=
  EngineWrite s s' Q R ∨ (OldTreeClear s s' ∧ Q = [] ∧ R = [])

theorem closed_inv : Inv takenClosed := by
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- `takenClosed` keeps every invariant of the evidence and the plan (`KeptAll`), `PullKept` among them: its pull
request is closed. -/
theorem closed_keptAll : Progress.KeptAll takenClosed := by decide +kernel

theorem clear_old : OldTreeClear takenClosed treeCleared := by
  unfold OldTreeClear
  refine ⟨by unfold OldClearedRows; decide +kernel, by unfold OldClearedPulls PullCleared; decide +kernel, by kdecide,
    by decide +kernel, fun k hk => ?_, by decide +kernel, fun k hk => ?_, rfl⟩
  · have hl : takenClosed.runs.length = 1 := by decide +kernel
    obtain rfl : k = 0 := by omega
    decide +kernel
  · have hl : takenClosed.tasks.length = 1 := by decide +kernel
    obtain rfl : k = 0 := by omega
    exact Or.inl (by decide +kernel)

def clearActs : List Act := [.write treeCleared]

/-- The state the clear's fact leaves. -/
def clearPlanted : State := factOf step takenClosed clearActs 300 [] []

theorem clear_acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W takenClosed treeCleared [] []) : FactActsWith W Contract step 300 [] [] takenClosed [] clearActs := by
  simp only [clearActs, FactActsWith, ActsOKWith, Progress.CloseOK, ActsOK, true_and]
  refine ⟨[], [], hW, ?_⟩
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

theorem clear_stuck : ¬ Progressing (fun _ => True) clearPlanted :=
  Close.Cx.not_progressing_of (t := clearPlanted.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
    (Close.Cx.idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

theorem clear_stated : Close.StatedExcluded clearPlanted :=
  ⟨not_finishedAttesterUncovered (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem clear_refutes_of (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W takenClosed treeCleared [] []) (K : State → Prop) (hK : K takenClosed)
    (L : State → List Act → Core.Time → List Act → List Act → Prop) (hL : L takenClosed clearActs 300 [] []) :
    ¬ FactKeepsProgressExcludedWith W Contract K L step := fun h =>
  clear_stuck ((h (fun _ => True) takenClosed clearActs 300 [] [] closed_inv hK (clear_acts_ok W hW) hL).2
    clear_stated (fun _ _ _ => trivial))

/-- **The old clear refutes the guarantee**, for every invariant of the evidence `takenClosed` keeps (`KeptAll`,
`closed_keptAll`) and every loads condition the fact meets. -/
theorem clear_refutes (K : State → Prop) (hK : K takenClosed)
    (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L takenClosed clearActs 300 [] []) : ¬ FactKeepsProgressExcludedWith PlantedClear Contract K L step :=
  clear_refutes_of PlantedClear (Or.inr ⟨clear_old, rfl, rfl⟩) K hK L hL

/-! ## The old clear, then the merger's start -/

/-- The merger's new run at `m`'s merge, entry 2. -/
def newOpen : OpenRun := { mergerOpenRun with entry := 2 }

def newRun : Run := { mergerRun with entry := 2, given := true }

/-- The promotion's `SettleStart` at `m`'s merge, which ends the merger's open run of entry 1 there before the start
(`StartRunApart`: one open run of a place). -/
def settleAt : Event := NewSettleStart 300 "m" 2

def settled : State := (step treeCleared settleAt).1

/-- The merger's start after the old clear: the copy's start writes no first row where a row of its key stands. -/
def restarted : State := startWrite settled newOpen newRun (withoutSignOffAt settled "m" 2)

theorem restart_write : EngineWrite settled restarted [] [("m", 2)] :=
  EngineWrite.startRun settled newOpen newRun _ (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (Or.inl rfl)
    (by unfold StartsStep; decide +kernel) (by decide +kernel) (by decide +kernel)

def restartActs : List Act := [.write treeCleared, .event settleAt, .write restarted]

def restartPlanted : State := factOf step takenClosed restartActs 300 [] []

theorem restart_acts_ok (W : State → State → List (String × Int64) → List (String × Int64) → Prop)
    (hW : W takenClosed treeCleared [] []) (hS : W settled restarted [] [("m", 2)]) :
    FactActsWith W Contract step 300 [] [] takenClosed [] restartActs := by
  simp only [restartActs, FactActsWith, ActsOKWith, Progress.CloseOK, ActsOK, true_and]
  refine ⟨[], [], hW, ?_⟩
  repeat' apply And.intro
  all_goals first
    | exact ⟨fun _ => 0, by kdecide⟩
    | (refine ⟨[], [("m", 2)], hS, ?_⟩
       repeat' apply And.intro
       all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide)
    | kdecide

theorem restart_stuck : ¬ Progressing (fun _ => True) restartPlanted :=
  Close.Cx.not_progressing_of (t := restartPlanted.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
    (Close.Cx.idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

theorem restart_stated : Close.StatedExcluded restartPlanted :=
  ⟨not_finishedAttesterUncovered (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **The old clear, then the merger's start, refutes the guarantee**, for every invariant of the evidence
`takenClosed` keeps and every loads condition the fact meets. -/
theorem restart_refutes (K : State → Prop) (hK : K takenClosed)
    (L : State → List Act → Core.Time → List Act → List Act → Prop)
    (hL : L takenClosed restartActs 300 [] []) : ¬ FactKeepsProgressExcludedWith PlantedClear Contract K L step :=
  fun h => restart_stuck ((h (fun _ => True) takenClosed restartActs 300 [] [] closed_inv hK
    (restart_acts_ok PlantedClear (Or.inr ⟨clear_old, rfl, rfl⟩) (Or.inl restart_write)) hL).2
    restart_stated (fun _ _ _ => trivial))

/-- **Control: the engine's clear refuses the old clear's write**: it keeps the own pull request of a task standing at
its merge (`ClearedPulls`, LEGION 2026-12-19 09:35:20Z, part (A)) and resets every row's completion (`ClearedRows`,
part (2')). -/
theorem clear_control : ¬ ClearedPulls takenClosed treeCleared ∧ ¬ ClearedRows treeCleared.rows := by
  constructor
  · rintro ⟨h | ⟨hn, -⟩, -, -⟩
    · have hh := congrArg PullRequest.head h.2
      exact absurd hh (by decide +kernel)
    · exact hn ⟨takenClosed.tasks.getD 0 default, by decide +kernel, by decide +kernel⟩
  · unfold ClearedRows; decide +kernel

end Workflow.Faults.ProgressPullCleared

/--
info: 'Workflow.Faults.ProgressPullCleared.gitHub_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressPullCleared.gitHub_refutes

/--
info: 'Workflow.Faults.ProgressPullCleared.gitHub_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressPullCleared.gitHub_control

/--
info: 'Workflow.Faults.ProgressPullCleared.clear_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressPullCleared.clear_refutes

/--
info: 'Workflow.Faults.ProgressPullCleared.restart_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressPullCleared.restart_refutes

/--
info: 'Workflow.Faults.ProgressPullCleared.clear_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressPullCleared.clear_control
