import Cores.Workflow.ProgressStalls

/-!
# Routes to `MergeAtClosedPull` that rule 16a leaves open (INFRA-6532)

`Close.MergeAtClosedPull` (`ProgressClose.lean`): a task idle at its merge whose run's report is taken
(`ReportTaken`), its own pull request neither open, merged nor closed. Rule 16a (`Step.lean`, `report`) refuses a
current merger's report of a task at its merge whose own pull request has no state. Each route below starts from a
state that keeps `Inv` and `Kept`, holds no completed row and no `MergeAtClosedPull`, and its fact meets the fact's
contract (`FactActs`) and leaves `MergeAtClosedPull` with no next move (`Stalls`). Each item names what excludes the
route in Go, or that nothing does yet.

- `misnamed_stalls`: one core event. A merger's report that names another task, one with no merger step: `rolePlace`
  of that task is 0, so the report reads and writes the row of the newest merger run (`roleEntryRun`), the merge
  task's; it is not current (the run's phase is the merge), and `leftItsPhase` takes it (the named task's phase works
  no merger, the run ran unreported). Rule 16a reads the named task, not the merge task whose row the report completes.
  `misnamed_control`: the same report naming the merge task is refused 409 MERGE_NO_PULL_REQUEST. Excluded by: a
  report names its own run's task (`OwnRunNamed`; here the run its claim names is the merge task's). Go names a
  completion's task as the task of its claim's own run (`api/handoff.go:576-577`, `api/handoff_position.go:290,
  298-302, 333-338`); where keyed agents share a claim across tasks, rule 9a (HANDOFF_NOT_CURRENT_STEP, pending on
  branch `infra-6532/report-place`) keeps it.
- `ownRun_stalls`: one core event, under that premise (`OwnRunNamed`: the run the report names is of its task and
  records a step's phase; `ownRun_premise`). The task `t` the report names holds an earlier merger run under the claim
  `c` and no merger step, so `rolePlace` is 0 and the report reads the role's newest run (`roleEntryRun`), `m`'s merger
  run, which holds no claim: no worker check refuses it, the report names no entry, so no entry check does, and it is
  current for `t`. Rule 16a reads `t`; the report completes `m`'s merge row under `m`'s open merger run.
  `ownRun_control`: where `m`'s run holds the claim `c`, `reportedRun` names `m`'s run and the premise excludes the
  report. `ownRunLeft_stalls`: the same report where `t`'s run recorded another step's phase, so it is not current and
  rule 9a does not read it; `leftItsPhase` takes it. Both need `m`'s run to hold no claim. In Go every run holds one
  (`step_starts_claim_check`, `store/migrations/20261207052831_step_runs.up.sql:572`): where it is `c`, the route
  names `m` (`ownRun_control`), and where it is another, the worker check refuses the report
  (HANDOFF_NOT_THE_STEPS_WORKER). The copy's own read is fixed by plan task t-g1-p0, `infra-6532/place-zero-own-run`
  (a place-0 report reads and writes its own run's row).
- `otherRole_stalls`: one core event. A merge step whose role is not the merger (no part of `Contract` ties a merge
  step to the merger): its role's report is taken, and rule 16a reads only the merger. Excluded by: Go's plan
  validation refuses a merger step anywhere else and the loader gives the merger to merge places alone
  (`TestPremiseEveryMergeTheLoaderGivesIsTheMergers`), so no loaded merge step is another role's.
- `draft_stalls`: a GitHub write (`GitHubWrite` bounds only a merged, open or closed pull request) gives the merge task
  a pull request state that is none of the three, then the merger's report is taken. Excluded by: Go's one writer of
  a pull request's state (`PutPullRequest`, `record/store_pull_request_writes.go:103-132`) writes open, merged or
  closed (`record.PullRequestState`).
- `engineMove_stalls`: the engine's move (`EngineWrite.engineMove` leaves every field of the moved task but its id and
  line free) empties the pull request state of a task at its merge whose merger's report was taken while its pull
  request was open; the run's start it owes (`EngineWrite.startRun`) opens a run there. Excluded by: Go's move keeps
  the task's pull request but where the task had not started (`AssignTaskBranch`, `workflow/task_copy.go:35-51`), and
  a run's start clears the started role's row at its place (`clearHandoff`, `workflow/effects_handoffs.go:26-51,
  104-121`).
- `readmit_stalls`: a re-admission (`Readmitted` bounds only a merged pull request) empties that state, and the new
  generation's run's start (`EngineWrite.startRun`) at the merge reads the row the old generation's report completed.
  Excluded by: a run's start clears the started role's row at its place (`clearHandoff`, as above).

Each result holds no evidence, so no `Kept` that implies `NoMergeAtClosedPull` holds of every state with no evidence
(`kept_empty`).
-/

open Workflow Workflow.Progress Workflow.Progress.Close Workflow.Progress.Stalls

namespace Workflow.Witnesses.MergeOwnPullRoutes

/-- Unfold the predicates the write witnesses read, then decide. -/
macro "kdecide" : tactic => `(tactic| (
  try dsimp only [Rows.Contract, Rows.ImplementsAtSteps, OneMerge, OwesApart, EntriesBelow, RunsApart, NoHolds,
    Occupants, Readmitted, GitHubWrite, IdsPositive]
  decide +kernel))

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

/-- `m` stands at its merge, the only step of its line, with no pull request of its own. -/
def mTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- `t` stands at its implementation, the only step of its line. -/
def tTask : Task := { (default : Task) with id := "t", line := [implStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def implRun : Run :=
  { (default : Run) with task := "t", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

def mergerOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

def implOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "t", place := 1, role := Implementer, claim := "i", entry := 1 }

def rank (id : String) : Nat := if id == "m" then 1 else 0

/-- The merger's completion of entry 1 of generation 3, naming the task `task`. -/
def mergerReport (task : String) : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task, generation := 3, serving := 3, entry := 1,
    commit := "hp", record := "rec", version := 1, session := "s" }

/-! ## The merger's report naming another task -/

/-- `m`'s merger and `t`'s implementer run, each of entry 1 of generation 3; no row is written. -/
def both : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mTask, tTask], runningAgentsKnown := true, lastEffect := 2,
    runs := [mergerRun, implRun], openRuns := [mergerOpen, implOpen] }

def misnamedActs : List Act := [.event (NewReport 200 (mergerReport "t"))]

def misnamedEnd : State := factOf step both misnamedActs 300 [] []

/-- **The merger's report naming `t` completes `m`'s merge row.** From `both` (`Inv`, `Kept`, no row, no
`MergeAtClosedPull`) the fact of that one report meets its contract and leaves `m` idle at its merge, its merger's
report taken, with no pull request of its own and no next move; the result holds no evidence. Go excludes it: Go names
a completion's task as the task of its claim's own run, and rule 9a (pending, `infra-6532/report-place`) keeps that
where a claim is shared. -/
theorem misnamed_stalls :
    both.rows = [] ∧ NoMergeAtClosedPull both ∧ Stalls both misnamedActs 300 [] [] (misnamedEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull misnamedEnd (misnamedEnd.tasks.getD 0 default) ∧
      (rowAt misnamedEnd.rows "m" 1 Merger).completed = 200 ∧ misnamedEnd.evidence = [] := by
  refine ⟨rfl, by decide +kernel, ⟨by inv_dec rank, by decide +kernel, ?_, by decide +kernel, by decide +kernel,
    by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel, by decide +kernel⟩
  simp only [misnamedActs, FactActs, ActsOK, Progress.CloseOK]
  decide +kernel

/-- **Control**: the same report naming `m` is refused 409 MERGE_NO_PULL_REQUEST (rule 16a), the state as it was but
for the allocator. -/
theorem misnamed_control :
    (step both (NewReport 200 (mergerReport "m"))).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "MERGE_NO_PULL_REQUEST")] ∧
      (step both (NewReport 200 (mergerReport "m"))).1 = { both with lastEffect := 3 } := by
  refine ⟨by decide +kernel, by decide +kernel⟩

/-! ## A report of its own task whose role works no step of that task -/

/-- A merge step with no claim of its own. -/
def bareMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger }

def mBare : Task := { mTask with line := [bareMergeStep] }

/-- `m`'s merger run, entry 2, claimed by no agent (`claimOf` of a step with no claim). -/
def bareMergerRun : Run := { mergerRun with claim := "", entry := 2 }

def bareMergerOpen : OpenRun := { mergerOpen with claim := "", entry := 2 }

/-- An earlier merger run of `t` under the claim `c`, recorded at an implementing step's phase. -/
def oldMergerRun : Run :=
  { (default : Run) with task := "t", place := 1, role := Merger, claim := "c", entry := 1, given := true,
                         phase := Implementing }

/-- `m` runs its merge (entry 2, open, no row); `t` runs its implementation and holds an earlier merger run of `c`. -/
def ownRun : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mBare, tTask], runningAgentsKnown := true, lastEffect := 2,
    runs := [oldMergerRun, bareMergerRun, implRun], openRuns := [bareMergerOpen, implOpen] }

/-- `c`'s completion of its run of `t`, with no entry. -/
def lateReport : Report :=
  { (default : Report) with
    key := "late-1", claim := "c", role := Merger, task := "t", generation := 3, serving := 3, entry := 0,
    commit := "hp", record := "rec", version := 1, session := "s" }

def ownRunActs : List Act := [.event (NewReport 200 lateReport)]

def ownRunEnd : State := factOf step ownRun ownRunActs 300 [] []

/-- The run the report names (`reportedRun`, by its claim) is a run of the report's task `t`, recorded at a step's
phase; `t`'s line has no merger step, so `rolePlace` is 0. -/
theorem ownRun_names_own :
    (reportedRun ownRun lateReport).2 = true ∧ (reportedRun ownRun lateReport).1.task = "t" ∧
      (reportedRun ownRun lateReport).1.phase = Implementing ∧ rolePlace tTask Merger = 0 := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **A report of its own run completes another task's merge row.** `t`'s line has no merger step, so the report reads
the row of the role's newest run (`roleEntryRun`), `m`'s; that run has no claim, so no worker check refuses it; the
report has no entry, so no entry check does; it is current for `t` (its run's phase is `t`'s), and rule 16a reads `t`.
`m` is left idle at its merge, its merger's report taken, with no pull request of its own and no next move. In Go
`m`'s run holds a claim (`step_starts_claim_check`), so the route names `m` or the worker check refuses the report;
the copy's place-0 read is fixed by t-g1-p0 (`infra-6532/place-zero-own-run`). -/
theorem ownRun_stalls :
    ownRun.rows = [] ∧ NoMergeAtClosedPull ownRun ∧ Stalls ownRun ownRunActs 300 [] [] (ownRunEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull ownRunEnd (ownRunEnd.tasks.getD 0 default) ∧
      (rowAt ownRunEnd.rows "m" 1 Merger).completed = 200 ∧ ownRunEnd.evidence = [] := by
  refine ⟨rfl, by decide +kernel, ⟨by inv_dec rank, by decide +kernel, ?_, by decide +kernel, by decide +kernel,
    by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel, by decide +kernel⟩
  simp only [ownRunActs, FactActs, ActsOK, Progress.CloseOK]
  decide +kernel

/-- The report premise as Main states it (pending R2, rule 9a): the run the report names (`reportedRun`) is found, is
a run of the report's task, and records a step's phase; a merger's report of a verifying task while the merger's
completion is owed names a task whose own pull request merged. -/
def OwnRunNamed (s : State) (r : Report) : Prop :=
  (taskIndex s.tasks (scopeTask s r)).2 = true →
    (reportedRun s r).2 = true ∧
      (reportedRun s r).1.task = (s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default).id ∧
      (reportedRun s r).1.phase ≠ Admitted ∧ (reportedRun s r).1.phase ≠ Held ∧
      (reportedRun s r).1.phase ≠ AwaitingChildren ∧ (reportedRun s r).1.phase ≠ Verifying ∧
      (reportedRun s r).1.phase ≠ Done ∧
      (r.role = Merger → (s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default).state = TaskVerifying →
        s.mergerOwed = true →
        (s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default).pullState = PullRequestMerged)

/-- `ownRun` and its report meet that premise, and every merge step is the merger's. -/
theorem ownRun_premise :
    OwnRunNamed ownRun lateReport ∧ ∀ t ∈ ownRun.tasks, ∀ st ∈ t.line, st.phase = Merging → st.role = Merger := by
  unfold OwnRunNamed
  refine ⟨fun _ => ?_, by decide +kernel⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, fun _ h => absurd h (by decide +kernel)⟩ <;> decide +kernel

/-- **Control**: where `m`'s merger run holds the same claim `c` (one keyed agent), `reportedRun` names that run, `m`'s,
so the premise excludes the report. -/
theorem ownRun_control :
    ¬ OwnRunNamed { ownRun with runs := [oldMergerRun, { bareMergerRun with claim := "c" }, implRun] } lateReport := by
  unfold OwnRunNamed
  intro h
  exact absurd (h (by decide +kernel)).2.1 (by decide +kernel)

/-- `ownRun` where `t`'s merger run of `c` recorded a testing step's phase. -/
def ownRunLeft : State :=
  { ownRun with runs := [{ oldMergerRun with phase := Testing }, bareMergerRun, implRun] }

def ownRunLeftEnd : State := factOf step ownRunLeft ownRunActs 300 [] []

/-- **The same report, not current**: `t`'s run recorded a phase `t` does not stand at, so the report is not current
for `t` (rule 9a, HANDOFF_NOT_CURRENT_STEP on `infra-6532/report-place`, reads only a current report), and
`leftItsPhase` takes it (`t`'s phase works no merger; `m`'s run ran unreported). It completes `m`'s merge row under
`m`'s open merger run. As for `ownRun_stalls`, Go's runs hold a claim; t-g1-p0 fixes the copy's read. -/
theorem ownRunLeft_stalls :
    OwnRunNamed ownRunLeft lateReport ∧ ownRunLeft.rows = [] ∧ NoMergeAtClosedPull ownRunLeft ∧
      Stalls ownRunLeft ownRunActs 300 [] [] (ownRunLeftEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull ownRunLeftEnd (ownRunLeftEnd.tasks.getD 0 default) ∧ ownRunLeftEnd.evidence = [] := by
  refine ⟨?_, rfl, by decide +kernel, ⟨by inv_dec rank, by decide +kernel, ?_, by decide +kernel, by decide +kernel,
    by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel⟩
  · unfold OwnRunNamed
    refine fun _ => ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, fun _ h => absurd h (by decide +kernel)⟩ <;> decide +kernel
  · simp only [ownRunActs, FactActs, ActsOK, Progress.CloseOK]
    decide +kernel

/-! ## A merge step another role works -/

/-- A merge step the implementer works. -/
def implMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Implementer, claim := "i" }

def mImpl : Task := { mTask with line := [implMergeStep] }

def implMergeRun : Run := { implRun with task := "m", phase := Merging }

def implMergeOpen : OpenRun := { implOpen with task := "m" }

/-- `m`'s merge, worked by the implementer, its run of entry 1 open; no row is written. -/
def otherRole : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mImpl], runningAgentsKnown := true, lastEffect := 2,
    runs := [implMergeRun], openRuns := [implMergeOpen] }

def implReport : Report :=
  { (default : Report) with
    key := "impl-1", claim := "i", role := Implementer, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", record := "rec", version := 1, session := "s" }

def otherRoleActs : List Act := [.event (NewReport 200 implReport)]

def otherRoleEnd : State := factOf step otherRole otherRoleActs 300 [] []

/-- **A merge step the implementer works**: its report is taken, and `m` stands idle at its merge with no pull request
of its own and no next move. Go excludes it: no loaded merge step is another role's
(`TestPremiseEveryMergeTheLoaderGivesIsTheMergers`). -/
theorem otherRole_stalls :
    otherRole.rows = [] ∧ NoMergeAtClosedPull otherRole ∧
      Stalls otherRole otherRoleActs 300 [] [] (otherRoleEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull otherRoleEnd (otherRoleEnd.tasks.getD 0 default) ∧ otherRoleEnd.evidence = [] := by
  refine ⟨rfl, by decide +kernel, ⟨by inv_dec rank, by decide +kernel, ?_, by decide +kernel, by decide +kernel,
    by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel⟩
  simp only [otherRoleActs, FactActs, ActsOK, Progress.CloseOK]
  decide +kernel

/-! ## A pull request state that is none of the three -/

/-- `m`'s merger runs entry 1 of generation 3; no row is written, no pull request is held. -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mTask], runningAgentsKnown := true, lastEffect := 2,
    runs := [mergerRun], openRuns := [mergerOpen], entries := [{ role := Merger, entry := 1 }] }

/-- GitHub's write of `m`'s own pull request in the state `draft`. -/
def drafted : State := { mergeOwed with tasks := [{ mTask with pullState := "draft", pullRepo := "o/r", pullNumber := 7 }] }

def draftActs : List Act := [.write drafted, .event (NewReport 200 (mergerReport "m"))]

def draftEnd : State := factOf step mergeOwed draftActs 300 [] []

theorem drafted_github : GitHubWrite mergeOwed drafted.pullRequest drafted.rows drafted.tasks := by kdecide

/-- The GitHub write, then the merger's report, meet the fact's contract. -/
theorem draft_ok : FactActs step 300 [] [] mergeOwed [] draftActs := by
  have hw : EngineWrite mergeOwed drafted (mergeTakes mergeOwed drafted.tasks) [] :=
    EngineWrite.gitHub mergeOwed drafted.pullRequest drafted.linked drafted.rows drafted.tasks drafted_github
  refine ⟨trivial, _, _, hw, by contract_dec rank, by kdecide, by kdecide, ?_⟩
  simp only [ActsOK, Progress.CloseOK]
  decide +kernel

/-- **A GitHub write of a state none of open, merged or closed**, then the merger's report: rule 16a does not refuse
it, and `m` stands idle at its merge, its report taken, with no next move. Go excludes it: `PutPullRequest`, the one
writer of a pull request's state, writes open, merged or closed. -/
theorem draft_stalls :
    mergeOwed.rows = [] ∧ NoMergeAtClosedPull mergeOwed ∧
      Stalls mergeOwed draftActs 300 [] [] (draftEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull draftEnd (draftEnd.tasks.getD 0 default) ∧ draftEnd.evidence = [] :=
  ⟨rfl, by decide +kernel, ⟨by inv_dec rank, by decide +kernel, draft_ok, by decide +kernel, by decide +kernel,
    by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel⟩

/-! ## The engine's move, and a re-admission, emptying the pull request state -/

/-- `m`'s merger reported entry 1 of generation 3 while `m`'s own pull request was open: the row is completed, the run
open, `m` waits in the merge queue (M8). -/
def taken : State :=
  { mergeOwed with
    tasks := [{ mTask with pullState := PullRequestOpen, pullRepo := "o/r", pullNumber := 7 }],
    rows := [{ (default : Row) with task := "m", place := 1, role := Merger, claim := "m", commit := "hp",
                                    record := "rec", version := 1, session := "s", completed := 200 }] }

/-- The engine's move of `m` to the step it stands at, its pull request fields emptied. -/
def moved : State := withTask taken 0 mTask

/-- The run's start the move owes. -/
def movedRun : State := { moved with openRuns := moved.openRuns ++ [mergerOpen] }

def moveActs : List Act := [.write moved, .write movedRun]

def moveEnd : State := factOf step taken moveActs 300 [] []

/-- The engine's move, then the run's start it owes, meet the fact's contract. -/
theorem move_ok : FactActs step 300 [] [] taken [] moveActs := by
  have hm : EngineWrite taken moved _ _ := EngineWrite.engineMove taken 0 mTask (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (Or.inr ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩)
  have hs : EngineWrite moved movedRun _ _ := EngineWrite.startRun moved mergerOpen (by decide +kernel)
    (by decide +kernel)
  refine ⟨trivial, _, _, hm, by contract_dec rank, by kdecide, by kdecide, trivial, _, _, hs, by contract_dec rank,
    by kdecide, by kdecide, ?_⟩
  simp only [ActsOK, Progress.CloseOK]
  decide +kernel

/-- **The engine's move empties `m`'s pull request state**: the merger's report taken while it was open now stands with
no pull request of `m`'s own, and `m` has no next move. Go excludes it: the move keeps a started task's pull request,
and the run's start clears the started role's row at its place (`clearHandoff`). -/
theorem engineMove_stalls :
    NoMergeAtClosedPull taken ∧ NextMove (fun _ => True) taken (taken.tasks.getD 0 default) ∧
      Stalls taken moveActs 300 [] [] (moveEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull moveEnd (moveEnd.tasks.getD 0 default) ∧ moveEnd.evidence = [] :=
  ⟨by decide +kernel, .mergeQueued (by decide +kernel), ⟨by inv_dec rank, by decide +kernel, move_ok,
    by decide +kernel, by decide +kernel, by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)⟩, by decide +kernel, by decide +kernel⟩

/-- The re-admission of `taken` into generation 4, `m` carried with its pull request fields emptied. -/
def readmitted : State := { taken with generation := 4, runs := [], tasks := [mTask], mergerOwed := false }

def readmitOpen : OpenRun := { mergerOpen with generation := 4, entry := 0 }

/-- The new generation's run's start at `m`'s merge. -/
def readmitRun : State := { readmitted with openRuns := readmitted.openRuns ++ [readmitOpen] }

def readmitActs : List Act := [.write readmitted, .write readmitRun]

def readmitEnd : State := factOf step taken readmitActs 300 [] []

theorem taken_readmitted : Readmitted taken readmitted := by kdecide

/-- The re-admission, then the new generation's run's start, meet the fact's contract. -/
theorem readmit_ok : FactActs step 300 [] [] taken [] readmitActs := by
  have hs : EngineWrite readmitted readmitRun _ _ := EngineWrite.startRun readmitted readmitOpen (by decide +kernel)
    (by decide +kernel)
  refine ⟨trivial, _, _, EngineWrite.readmit _ _ taken_readmitted, by contract_dec rank, by kdecide, by kdecide,
    trivial, _, _, hs, by contract_dec rank, by kdecide, by kdecide, ?_⟩
  simp only [ActsOK, Progress.CloseOK]
  decide +kernel

/-- **A re-admission empties `m`'s pull request state**, and the new generation's run's start at `m`'s merge reads the
row the old generation's report completed: `m` has no next move. Go excludes it: the run's start clears the started
role's row at its place (`clearHandoff`). -/
theorem readmit_stalls :
    Stalls taken readmitActs 300 [] [] (readmitEnd.tasks.getD 0 default) ∧
      MergeAtClosedPull readmitEnd (readmitEnd.tasks.getD 0 default) ∧ readmitEnd.evidence = [] :=
  ⟨⟨by inv_dec rank, by decide +kernel, readmit_ok, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    by decide +kernel, by decide +kernel⟩

end Workflow.Witnesses.MergeOwnPullRoutes

/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.misnamed_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.misnamed_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.misnamed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.misnamed_control
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.otherRole_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.otherRole_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.draft_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.draft_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.engineMove_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.engineMove_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.readmit_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.readmit_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.ownRun_names_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.ownRun_names_own
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.ownRun_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.ownRun_stalls
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.ownRun_premise' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.ownRun_premise
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.ownRun_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.ownRun_control
/-- info: 'Workflow.Witnesses.MergeOwnPullRoutes.ownRunLeft_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.MergeOwnPullRoutes.ownRunLeft_stalls
