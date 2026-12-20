import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressKept
import Cores.Workflow.ProgressReportOpen

/-!
# The close of a fact against progress: a state for each finding `ProgressClose.lean` names (INFRA-6532)

`CloseProgress step` (`ProgressWhole.lean`) is false over the copy. For each finding below this file gives a concrete
state `s` and the close at time 300 with no engine acts between its events (`closeFact step s 300 []`, `mid = []`:
`Settle`, then `AgentAvailable` at the issue's generation) such that `s` and the close's result keep the invariant
(`Inv`), the close meets its contract (`CloseOK step 300 [] s`: both events of the close mint ids above 0), the result
keeps `Kept` (every pass of its evidence records a read head), it is in the finding's configuration, and the issue,
which wants agents, has an open task with no next move (`¬ Progressing`). Every state is decided by the kernel
(`decide +kernel`); the needs' rank is given where a task needs another.

- `cx_mergeAtClosedPull`: the merge at rest while the issue holds no pull request (neither open, merged nor closed), a
  state of `Inv` the close leaves with no next move. The merger's report while the issue holds no pull request is
  refused now (`merger_report_refused`, merger-no-pull-refused; that route planted in `Faults/MergeAtClosedPull.lean`),
  and so is GitHub's write emptying the pull request of a task at its merge (`gitHub_clear_refused`, LEGION
  2026-12-19 05:29:34Z); `fact_mergeAtClosedPull` is that route before the rule.
- `cx_finishedAttesterVerifying` (a done attester while a task verifies: the rerun's guard (a)),
  `cx_ownAttestationStale` (one implementing task, which the stale-evidence rerun skips) and `cx_workNotStandingImpl`
  (a wait whose work does not stand, of a task that implements).
  `ProgressCloseCx3.lean` holds the other case of an attester that implements (`cx_selfFail`) and the control that
  `Kept` excludes a current pass with no read head.
- The states the copy now moves, each read by the kernel, once counterexamples of findings since removed or narrowed:
  `pullMoved_control` (the last pass returns the task whose pull request moved after its pass; the read answer that led
  there is refused by the engine's guard, `pullMoved_answer_refused`), `approvalBehind_control` (the settle enters the
  review again), `unreadableGate_control` (the last pass rejoins the unreadable merge), `workUnstood_control` (the
  settle rejoins the wait whose work does not stand), `mainUnstood_control` (the same on main),
  `testerOnMain_control` (the rerun takes a done attester on main) and `passedOnMain_control` (the settle rejoins a
  passed attester on main).
- `gate_rerun_control`: the merge task at its gate and its input wait for each other in `gateDeadlock` (`gate_cycle`,
  `gate_no_moves`), and the close's stale-evidence rerun (LEGION 2026-12-18 07:39Z) rejoins the merge task (M5), so
  every open task has a next move. `gate_stale_control`: where the merge task's join is stale the settle rejoins it
  too. `read_after_return_control`: a read of the merge task answered after its need returned leaves no deadlock.
- `closeProgress_false : ¬ CloseProgress step`.

Each docstring says what the copy does and whether a fact the engine can apply reaches the configuration (a copy
defect) or only a state of `Inv` that no fact reaches (an invariant gap). A route named but not built here as a fact is
marked as read from the code.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Cx

/-! ## Deciding the statement's parts -/

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (MergeAtClosedPull s t) := by unfold MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (NoMergeAtClosedPull s) := by unfold NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (InputsHeaded s t) := by unfold InputsHeaded; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnstood s t) := by unfold WorkUnstood; infer_instance
instance (s : State) : Decidable (WorkNotStanding s) := by unfold WorkNotStanding; infer_instance

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered, whatever it reaches. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-- `Kept` of a concrete state: every pass of its evidence records a read head, and no passed task merges. -/
theorem kept_of {s : State} (h : PassReadHead s) (hP : PassedNoMerge s) : Kept s := ⟨h, hP⟩

/-- `Kept` of a concrete state, decided. -/
macro "kept_dec" : tactic =>
  `(tactic| exact kept_of (by unfold PassReadHead; decide +kernel) (by unfold PassedNoMerge; decide +kernel))

/-- `Contract` of a concrete state, the needs ranked by `r`: every other part is decided. -/
syntax "contract_dec " term : tactic
macro_rules
  | `(tactic| contract_dec $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel))

/-- `Inv` of a concrete state, the needs ranked by `r`. -/
syntax "inv_dec " term : tactic
macro_rules
  | `(tactic| inv_dec $r) =>
    `(tactic| (unfold Inv; exact ⟨by contract_dec $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-- The close with no engine acts between its events (`mid = post = []`) meets its contract where its `Settle` and its
`AgentAvailable` each mint ids above 0. -/
theorem closeOK_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    CloseOK step tm [] [] s :=
  ⟨h1, rfl, h2, rfl, trivial⟩

/-! ## Reading no next move -/

/-- No task of `s` has a next move where no task of `s` waits for nothing, for its agent or for a join, or has its
read due: every case but M6 needs one of these of its own task (`needsWait` and `startReady` need it unstarted, so
idle; `waitsOnInput` needs it idle), and M6 needs a next move of another task of `s`. By induction on `NextMove`, so a
cycle of waits (M6) has no next move. -/
theorem no_move_all {reaches : Notice → Prop} {s : State}
    (h : ∀ x ∈ s.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
      ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue s x)) :
    ∀ x, NextMove reaches s x → x ∉ s.tasks := by
  intro x hx
  induction hx with
  | owed hi _ => exact fun hm => (h _ hm).1 hi
  | held _ hs hw => exact fun hm => (h _ hm).2.1 ⟨hs, hw⟩
  | report hi _ _ => exact fun hm => (h _ hm).1 hi
  | read ha hr => exact fun hm => (h _ hm).2.2.2 ⟨ha, hr⟩
  | join hs hw => exact fun hm => (h _ hm).2.2.1 ⟨hs, hw⟩
  | waitsOn _ hw _ ih => exact fun _ => ih hw.mem
  | waitsOnInput hi => exact fun hm => (h _ hm).1 hi
  | notice _ hn _ => exact fun hm => by cases hn <;> exact (h _ hm).1 ‹Idle _›
  | mergeQueued hq => exact fun hm => (h _ hm).1 hq.1
  | needsWait hu => exact fun hm => (h _ hm).1 hu.idle
  | startReady hu => exact fun hm => (h _ hm).1 hu.idle

/-- A task idle at its merge has no next move where no start is owed to it, its run's report is not owed, its merge
step attests nothing, and the issue's own pull request is neither open, nor merged, nor closed: M7's notices need
another phase or a merged or closed pull request, M8 an open one, M6 for an idle attester (`waitsOnInput`) a step that
attests, and M6 for an unstarted task and M9 need it at place 0, where no step, so no merge, stands. -/
theorem idle_merge_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hM : phaseAt t = Merging) (hOp : s.pullRequest.state ≠ PullRequestOpen)
    (hMg : s.pullRequest.state ≠ PullRequestMerged) (hCl : s.pullRequest.state ≠ PullRequestClosed)
    (hA : (stepAt t t.«at»).1.attests = false) :
    ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ _ hr => exact hR (reportOpen_owed hr)
  | read ha _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
  | waitsOnInput _ _ _ _ ha => rw [hA] at ha; exact absurd ha (by decide +kernel)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact absurd (hM.symm.trans hp) (by decide +kernel)
    | pullRequestElsewhere _ hp _ => exact absurd (hM.symm.trans hp) (by decide +kernel)
    | mergedIntoIssueBase _ _ hm => exact hMg hm
    | closeHeld _ _ hm => exact hMg hm
    | pullRequestClosed _ _ hc => exact hCl hc
    | reviewRound _ hp _ => exact absurd (hM.symm.trans hp) (by decide +kernel)
  | mergeQueued hq => exact hOp hq.2.2
  | needsWait hu =>
    have h0 : phaseAt t = (default : LineStep).phase := by unfold phaseAt stepAt; rw [hu.2.2]; rfl
    exact absurd (hM.symm.trans h0) (by decide +kernel)
  | startReady hu =>
    have h0 : phaseAt t = (default : LineStep).phase := by unfold phaseAt stepAt; rw [hu.2.2]; rfl
    exact absurd (hM.symm.trans h0) (by decide +kernel)

/-- An issue that wants agents with an open task that has no next move does not progress. -/
theorem not_progressing_of {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ht : t ∈ s.tasks) (hF : Finished t = false) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ⟨ht, hF⟩)

/-- A state of one task progresses where that task, if open, has a next move. -/
theorem progressing_one {reaches : Notice → Prop} {s : State} (hl : s.tasks = [s.tasks.getD 0 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_singleton] at hx
  subst hx
  exact h0 hF

/-- A state of two tasks progresses where each, if open, has a next move. -/
theorem progressing_two {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default))
    (h1 : Finished (s.tasks.getD 1 default) = false → NextMove reaches s (s.tasks.getD 1 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · exact h0 hF
  · exact h1 hF

/-! ## The steps -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

def testPlain : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", attests := true }

def reviewPlain : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-! ## The merge at rest on a pull request the record does not hold (`MergeAtClosedPull`) -/

/-- Task `m` of an issue in generation 3 stands idle at its merge, the only step of its line; the run of the merger is
open at place 1 in the generation and is the generation's run of entry 1; the issue's own pull request is neither
open, nor merged, nor closed (its state is empty: the record holds no pull request of the issue). -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

def mergerRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true,
                         phase := Merging }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- Before the merger reports: the merger's row is not written, so the report is owed (M3). -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp" },
    runs := [mergerRun], openRuns := [mergerOpenRun] }

/-- The merger's row of place 1 completed at 200 with the report's claim, commit and record, the report's key spent,
and the issue moved at 200: what `report` wrote of the merger's report before merger-no-pull-refused. -/
def mergeAtRest : State :=
  { mergeOwed with
    movedAt := 200, applied := [{ key := "merger-1", report := "" }],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Merger, claim := "m", commit := "hp", record := "rec", version := 1,
      session := "s", completed := 200 }] }

/-- The merger's completion of `m`'s merge, entry 1 of generation 3, at the pull request's head. -/
def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", write := WriteWritten, record := "rec", version := 1, session := "s" }

/-- The close leaves the merge at rest as it is. -/
theorem mergeAtRest_close : closeFact step mergeAtRest 300 [] [] = mergeAtRest := by decide +kernel

/-- **The merge at rest on a pull request the record does not hold.** Task `m` stands idle at its merge, the merger's
run is open at that place in the generation, its row is completed, and the issue's own pull request is neither open,
nor merged, nor closed. The close changes nothing: the settle keeps the run (its task stands idle at its place,
`runOver`), no pass of the settle moves a task idle at its merge, and no agent waits. No case of `NextMove` reads the
configuration: the report is taken (M3 needs it owed), M8 needs the pull request open, M7's merge notices need it
merged, and its close notice (`NoticeOwed.pullRequestClosed`, LEGION 2026-12-18 08:34Z) needs it closed. The
merger's report while the issue holds no pull request is refused now (`merger_report_refused`), and so is GitHub's
write emptying the pull request of a task at its merge (`gitHub_clear_refused`; the route before that rule,
`fact_mergeAtClosedPull`). -/
theorem cx_mergeAtClosedPull :
    Inv mergeAtRest ∧ Inv (closeFact step mergeAtRest 300 [] []) ∧ CloseOK step 300 [] [] mergeAtRest ∧
      Kept (closeFact step mergeAtRest 300 [] []) ∧ ¬ NoMergeAtClosedPull (closeFact step mergeAtRest 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step mergeAtRest 300 [] []) := by
  rw [mergeAtRest_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by kept_dec, by decide +kernel, ?_⟩
  exact not_progressing_of (t := mergeTask) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The merger's report while the issue holds no pull request is refused** (merger-no-pull-refused, merged into
`infra-6532/progress-b` at f790b3b4). From `mergeOwed`, which keeps the invariant and where task `m`'s merger report is
owed, the merger's report is refused (`MERGE_NO_PULL_REQUEST`): it writes no row and no task, so `m`'s report stays
owed. At `infra-6532/progress-b` 35ed9316 the copy took it, and the fact's close left `mergeAtRest`; the route is
planted against that copy in `Faults/MergeAtClosedPull.lean`. Restated 2026-12-20 (LEGION 11:08:59Z, M3 bound to a
completion the core takes): its second conjunct was `NextMove (fun _ => True) mergeOwed mergeTask`, by the M3 before
it, which the bound M3 no longer gives, every completion of the merger being refused: `m` there is the named stall
`Close.NothingToMerge` (`Witnesses/ReportRefusals.lean`, `NothingToMerge`; `Faults/ReportRefusedM3.lean`). -/
theorem merger_report_refused :
    Inv mergeOwed ∧ ReportOwed mergeOwed mergeTask ∧
      (step mergeOwed (NewReport 200 mergerReport)).1.rows = [] ∧
      (step mergeOwed (NewReport 200 mergerReport)).1.tasks = mergeOwed.tasks ∧
      (step mergeOwed (NewReport 200 mergerReport)).2.map (·.refuse.code) = ["MERGE_NO_PULL_REQUEST"] :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `mergeOwed` with the merging task's own pull request open at `hp` (its record task named, so the report of `m` loads
it, `Progress.loadFor`). -/
def mergeOwedOpen : State :=
  { mergeOwed with
    pullRequest := { (default : PullRequest) with head := "hp", state := PullRequestOpen, task := "m" } }

/-- The state the merger's report leaves of `mergeOwedOpen`: taken, the merger's row completed at 200. -/
def mergeTaken : State := (step mergeOwedOpen (NewReport 200 mergerReport)).1

/-- GitHub's write that empties the issue's unmerged pull request (`GitHubWrite`: "An unmerged pull request's fields
may empty", `ClearEarlierRunPullRequest`, `workflow/pullrequest.go:1751-1766`; `links.go:193`). -/
def pullCleared (s : State) : State := { s with pullRequest := default }

/-- The fact: the merger's report at 200 while the pull request is open, GitHub's write emptying it, then the close at
300 with no engine acts. -/
def clearFact : List Act := [.event (NewReport 200 mergerReport), .write (pullCleared mergeTaken)]

/-- GitHub's write that empties the unmerged pull request meets `GitHubWrite`: no merge to main to keep, every row
and task as they were. -/
theorem pullCleared_write : GitHubWrite mergeTaken (pullCleared mergeTaken) :=
  ⟨fun h => absurd h.1 (by decide +kernel), fun _ _ _ => rfl, rfl, fun _ _ => ⟨rfl, id⟩, rfl⟩

/-- **The control: the GitHub write keeps the own pull request of a task at its merge** (LEGION 2026-12-19 05:29:34Z,
`GitHubKeepsOwn`, a premise of `EngineWrite.gitHub`): `m` runs at its merge and its pull request is open, so the
write that empties it is no GitHub write of the copy. -/
theorem gitHub_clear_refused : ¬ GitHubKeepsOwn mergeTaken (pullCleared mergeTaken) := by decide +kernel

/-- **The route before the own-row rule** (restated: before LEGION's ruling of 2026-12-19 05:29:34Z it was a fact of
the copy, `FactActs step 300 [] mergeOwedOpen [] clearFact`, from which `factKeepsProgress_false` followed). From
`mergeOwedOpen`, which keeps the invariant and where `m` has M3 (its report is owed), the merger's report is taken
(its row completed: the pull request is open, so `MERGE_NO_PULL_REQUEST` does not refuse it); GitHub's write emptying
the unmerged pull request meets the write's other premises (`KeepsBranchMerge`, `GitHubWrite`) but not the own-row
rule (`gitHub_clear_refused`); its state, which the close leaves, has `m` idle at its merge with its report taken and
no pull request, so with no next move. -/
theorem fact_mergeAtClosedPull :
    Inv mergeOwedOpen ∧ NextMove (fun _ => True) mergeOwedOpen mergeTask ∧
      (step mergeOwedOpen (NewReport 200 mergerReport)).1 = mergeTaken ∧
      KeepsBranchMerge mergeTaken (pullCleared mergeTaken) ∧ GitHubWrite mergeTaken (pullCleared mergeTaken) ∧
      ¬ GitHubKeepsOwn mergeTaken (pullCleared mergeTaken) ∧
      factOf step mergeOwedOpen clearFact 300 [] [] = pullCleared mergeTaken ∧
      Inv (pullCleared mergeTaken) ∧ ¬ NoMergeAtClosedPull (pullCleared mergeTaken) ∧
      ¬ Progressing (fun _ => True) (pullCleared mergeTaken) := by
  refine ⟨by inv_dec (fun _ => 0), NextMove.report (by decide +kernel) (by decide +kernel)
    (Close.reportOpen_of_by (by decide +kernel)), rfl,
    fun _ h _ => absurd h (by decide +kernel), pullCleared_write, gitHub_clear_refused, by decide +kernel,
    by inv_dec (fun _ => 0), by decide +kernel, ?_⟩
  exact not_progressing_of (t := mergeTask) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-! ## A pull request that moved after the pass: the copy returns the task -/

/-- Task `a` implements, passed at `h1`, joined at `h1`, and the read of its own head `h1` stands; its own pull
request is open at `h2`. -/
def movedTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], pullState := PullRequestOpen, pullHead := "h2" }

/-- The run of `a`'s implementation, entry 1, stands in the generation's runs. -/
def implRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

def pullMoved : State :=
  { (default : State) with
    generation := 1, attests := true, tasks := [movedTask], runs := [implRun], runningAgentsKnown := true }

/-- Before the read of `a`'s head is answered: `a`'s read is due (M4), the settle asked it (`finishPass`). -/
def pullMovedUnread : State := { pullMoved with tasks := [{ movedTask with joinedInputs := [] }] }

/-- **The state the finding `PullMovedAfterPass` named now moves** (LEGION 2026-12-18 08:34Z, `PullHeadRules`). Task
`a` passed at `h1` and its own head's read stands, while its own pull request is open at `h2`: the settle's last pass
returns it to its implementation (`returnsLacking`: it implements and `pullMovedAfterPass`), running there with its
start owed (M1), its count of returns raised. Before the decision the close changed nothing and `a` had no next move
(`cx_pullMovedAfterPass` at `infra-6532/progress` da0c2cae). -/
theorem pullMoved_control :
    Inv pullMoved ∧ ((closeFact step pullMoved 300 [] []).tasks.getD 0 default).state = TaskRunning ∧
      ((closeFact step pullMoved 300 [] []).tasks.getD 0 default).pass = 1 ∧
      ∀ reaches, Progressing reaches (closeFact step pullMoved 300 [] []) := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, fun reaches => ?_⟩
  exact progressing_one (by decide +kernel) fun _ => NextMove.owed (by decide +kernel) (by decide +kernel)

/-- **The read answer that reached `PullMovedAfterPass` is refused.** The answer of the read of `a`'s head at `h1`,
while `a`'s own pull request stands at `h2`, is outside the engine's guard (`PullHeadRules.ReadAnswerOK`: a task with a
pull request is read at its pull request's head), so `EngineWrite.readAnswer` no longer takes it; the fact
`fact_pullMovedAfterPass` (da0c2cae) is no fact of the copy. -/
theorem pullMoved_answer_refused :
    ¬ PullHeadRules.ReadAnswerOK pullMovedUnread 0 [{ key := "head:a", head := "h1" }] := by
  decide +kernel

/-! ## An attester finished before its input passed again (`FinishedAttesterUncovered`) -/

/-- Task `a` implements and passed again at `h1`, its own head read; the read compared the inputs `a` needs now (none),
so it stands (`readStands`). -/
def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

/-- Task `b`, `a`'s tester, is done, and its last passed head is on main (`passedHeadOnMain`, the engine's ancestry
read). -/
def mainTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }], passedHeadOnMain := true }

/-- `b`'s evidence attests `a` at `h0`. -/
def testerOnMain : State :=
  { (default : State) with
    generation := 1, attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- `b` needs `a`. -/
def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **The state `cx_finishedAttesterOnMain` named now moves** (LEGION 2026-12-18 20:55Z, `OnMainRerun.rerun_on_main`).
Task `a` passed again at `h1`; its tester `b` is done, its last passed head on main, and attests `a` at `h0`. The
settle's rerun of the done attesters now takes `b` on main too: it is rejoined, waiting for its join (M5), and `a`
waits for `b`, an attester that reads it and does not cover it (M6). Before the decision the close changed nothing and
`a` had no next move (`cx_finishedAttesterOnMain` at `infra-6532/progress-g2` f4610ac2; planted against the rerun that
skipped it in `Faults/FinishedOnMainRerun.lean`). -/
theorem testerOnMain_control :
    Inv testerOnMain ∧ ((closeFact step testerOnMain 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step testerOnMain 300 [] []) := by
  refine ⟨by inv_dec testerRank, by decide +kernel, fun reaches => ?_⟩
  have hb : NextMove reaches (closeFact step testerOnMain 300 [] [])
      ((closeFact step testerOnMain 300 [] []).tasks.getD 1 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_two (by decide +kernel) (fun _ => NextMove.waitsOn (Or.inl (by decide +kernel)) ?_ hb)
    fun _ => hb
  exact WaitsFor.attester (x := ((closeFact step testerOnMain 300 [] []).tasks.getD 0 default).id) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- `b`, `a`'s tester, passed (not done), its last passed head on main: it stands on main, so it is finished. -/
def passedTester : Task := { mainTester with state := TaskPassed }

def passedOnMain : State := { testerOnMain with tasks := [inputAgain, passedTester] }

/-- **A passed attester on main whose evidence went stale is rejoined** (LEGION 2026-12-18 20:16Z: the settle's
rejoin of a passed attester whose own evidence is stale, on main or not, `Step.lean`'s `settlePass`). As
`testerOnMain`, with `b` passed rather than done: the close rejoins `b`, which waits for its join (M5), and `a` waits
for `b` (M6). Before the rule the close left the state as it was and `a` had no next move: the end of
`Witnesses/ReachFinishedOnMain.lean`'s route at `infra-6532/progress-b` 373dcb6b. -/
theorem passedOnMain_control :
    Inv passedOnMain ∧ ((closeFact step passedOnMain 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step passedOnMain 300 [] []) := by
  refine ⟨by inv_dec testerRank, by decide +kernel, fun reaches => ?_⟩
  have hb : NextMove reaches (closeFact step passedOnMain 300 [] [])
      ((closeFact step passedOnMain 300 [] []).tasks.getD 1 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_two (by decide +kernel) (fun _ => NextMove.waitsOn (Or.inl (by decide +kernel)) ?_ hb)
    fun _ => hb
  exact WaitsFor.attester (x := ((closeFact step passedOnMain 300 [] []).tasks.getD 0 default).id) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- `b`, `a`'s tester, done, off main. -/
def doneTester : Task := { mainTester with passedHeadOnMain := false }

/-- A merge task `z`, verifying. -/
def verifyingMerge : Task :=
  { (default : Task) with id := "z", line := [mergeStep], «at» := 1, state := TaskVerifying, passedHead := "hz",
                          joinedHead := "hz" }

def otherVerifying : State := { testerOnMain with tasks := [inputAgain, doneTester, verifyingMerge] }

/-- The close leaves `otherVerifying` as it is. -/
theorem otherVerifying_close : closeFact step otherVerifying 300 [] [] = otherVerifying := by decide +kernel

/-- **Guard (a) of the rerun: a done attester while a task of the issue verifies.** As `testerOnMain`, with `b` done
off main and a third task `z` verifying. The rerun of the done attesters takes no task while a task of the issue
verifies (`rerunsDone`'s guard (a), LEGION 2026-12-18 15:08Z: once a task is verifying, R22 hands defects to the next
change), so the close changes nothing (`otherVerifying_close`) and `a` has no next move. This is the guard's case as
decided, not a fact route: whether a fact reaches it is not read here. -/
theorem cx_finishedAttesterVerifying :
    Inv otherVerifying ∧ Inv (closeFact step otherVerifying 300 [] []) ∧ CloseOK step 300 [] [] otherVerifying ∧
      Kept (closeFact step otherVerifying 300 [] []) ∧
      FinishedAttesterUncovered (closeFact step otherVerifying 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step otherVerifying 300 [] []) := by
  rw [otherVerifying_close]
  refine ⟨by inv_dec testerRank, by inv_dec testerRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by kept_dec, ⟨inputAgain, doneTester, "a", by decide +kernel, by decide +kernel, by decide +kernel,
      by decide +kernel, AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      by decide +kernel, fun h => absurd h.1 (by decide +kernel)⟩, ?_⟩
  exact not_progressing_of (t := inputAgain) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## An attestation that went stale (`OwnAttestationStale`) -/

/-- Task `a` implements at place 1 and attests itself at its test, place 2; it passed, at `h1`, its own head read (the
read compared no input, so it stands); its test's evidence attests `a` at `h0`. -/
def staleSelf : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

def selfStale : State :=
  { (default : State) with
    generation := 1, attests := true, tasks := [staleSelf], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- The close leaves `selfStale` as it is. -/
theorem selfStale_close : closeFact step selfStale 300 [] [] = selfStale := by decide +kernel

/-- **Invariant gap (one implementing task whose own attestation went stale).** Task `a` passed at `h1`, its own head
read, while its own test's evidence attests it at `h0`. The close changes nothing (`selfStale_close`): `finishAttested`
skips `a` (its own attestation is not covered), the stale-evidence rerun skips it because it implements
(`rejoinAttester` returns at once for a task that implements), and `returnLacking` does not return it (its read stands,
and `containsAttestationHeads` reads only the evidence of `a`'s implementation inputs, of which it has none). Facts the
copy's contract accepts reach it only through two acts wider than the Go: a re-admission that carries an owed start
with no open run, and an open run in no run row, so the report of `a`'s test writes its pass at entry 0 and
`putAttestation` keeps the older pass. No run of the engine reaches it; the invariant that excludes it is that each
passed implementing task holds its own current pass at each attesting place (`ProgressSelfCovered.lean`, not yet a
part of `Kept`). -/
theorem cx_ownAttestationStale :
    Inv selfStale ∧ Inv (closeFact step selfStale 300 [] []) ∧ CloseOK step 300 [] [] selfStale ∧
      Kept (closeFact step selfStale 300 [] []) ∧ OwnAttestationStale (closeFact step selfStale 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step selfStale 300 [] []) := by
  rw [selfStale_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by kept_dec, by decide +kernel, ?_⟩
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- Task `t` implements and passed again at `h1`, the read of its own head `h1` standing. -/
def gateInput : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:t", head := "h1" }], readComparedKnown := true }

/-- The merge task `m` needs `t`; it waits at its merge's gate at its review, place 1, joined at `hm` with the inputs
`joined` (the read of its own head `hm`, and `t`); the read compared `t` at its passed head `h1`, as `m` needs now. -/
def gateMerge (joined : String) : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["t"], joinedHead := "hm", joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := joined }],
    pullHead := "hm", readComparedKnown := true, readCompared := [{ key := "t", head := "h1" }] }

/-- `m`'s review completed and approved at its pull request's head `hm`, and attested `t` at `h0`. -/
def gateState (joined : String) : State :=
  { (default : State) with
    generation := 1, attests := true, owner := "L-1/architect", tasks := [gateInput, gateMerge joined],
    runningAgentsKnown := true,
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "hm",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm" } }],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h0", readHead := "hm", verdict := VerdictPass }] }

/-- `m` needs `t`. -/
def gateRank (x : String) : Nat := if x = "m" then 1 else 0

/-- The merge task's join reads `t` at `h1`: the deadlock. -/
def gateDeadlock : State := gateState "h1"

/-- In `gateDeadlock` each of `t` and `m` waits for the other: `t`'s attestation reads its attester `m`, which does
not cover `t` at `h1` (`WaitsFor.attester`), and `m`'s gate waits for `t`, which is not done (`WaitsFor.gate`). -/
theorem gate_cycle : WaitsFor gateDeadlock gateInput (gateMerge "h1") ∧ WaitsFor gateDeadlock (gateMerge "h1") gateInput :=
  ⟨WaitsFor.attester (x := "t") (by decide +kernel) (by decide +kernel) (by decide +kernel) AttestReach.self
      (by decide +kernel) (by decide +kernel) (by decide +kernel),
    WaitsFor.gate (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

/-- In `gateDeadlock` neither `t` nor `m` has a next move, by induction on `NextMove` (`no_move_all`): neither waits
for nothing, for its agent or a join, neither's read is due (`t`'s own head is read; `m`'s need `t` is not done), and
each waits only for the other. -/
theorem gate_no_moves (reaches : Notice → Prop) :
    ¬ NextMove reaches gateDeadlock gateInput ∧ ¬ NextMove reaches gateDeadlock (gateMerge "h1") :=
  ⟨(no_move_all (by decide +kernel) _ · (by decide +kernel)),
    (no_move_all (by decide +kernel) _ · (by decide +kernel))⟩

/-- The merge task `m` after the close's rerun rejoined it: it waits for its join at its review, its pass and join
attempt raised. -/
def rerunMerge : Task := { gateMerge "h1" with wait := WaitJoin, pass := 1, joinAttempt := 1 }

/-- **The control of the stale-evidence rerun (LEGION 2026-12-18 07:39Z).** In `gateDeadlock` neither task has a next
move (`gate_no_moves`). Its close rejoins `m`, which implements nothing and is not on main, because its own evidence for
`t` attests `t` at `h0`, not at `t`'s passed head `h1` (`StaleEvidence.settle_rejoins_stale`): `m` waits for its join
(M5), and `t` waits for its attester `m` (M6). The same deadlock with `m` on main moves too: the settle rejoins `m` on
main (LEGION 2026-12-19 02:28:59Z, `ProgressCloseCx3.mainGate_control`). -/
theorem gate_rerun_control :
    Inv gateDeadlock ∧ (closeFact step gateDeadlock 300 [] []).tasks = [gateInput, rerunMerge] ∧
      ∀ reaches, Progressing reaches (closeFact step gateDeadlock 300 [] []) := by
  have hl : (closeFact step gateDeadlock 300 [] []).tasks = [gateInput, rerunMerge] := by decide +kernel
  refine ⟨by inv_dec gateRank, hl, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step gateDeadlock 300 [] []) rerunMerge :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  intro _ x ⟨hx, _⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · refine NextMove.waitsOn (u := rerunMerge) (Or.inl (by decide +kernel)) ?_ hm
    exact WaitsFor.attester (x := "t") (by rw [hl]; decide +kernel) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)
  · exact hm

/-! `m`'s read answer at `h1`, which took `gateState "h0"` to `gateDeadlock`, is no longer a write: `m`'s read is not
due (its need `t` is not done), and `EngineWrite.readAnswer` takes only a due read. -/

/-- `m` after the settle rejoined it: it waits for its join at its review, its pass and join attempt raised. -/
def rejoinedMerge : Task :=
  { gateMerge "h0" with wait := WaitJoin, pass := 1, joinAttempt := 1 }

/-- **The control of the deadlock**: the same state where `m`'s join still reads `t` at `h0` keeps the invariant, and
after the close every open task has a next move: the settle's loop finds `m`'s join stale and rejoins it
(`rejoinAttester`), so `m` waits for its join (M5), and `t` waits for its attester `m` (M6). -/
theorem gate_stale_control :
    Inv (gateState "h0") ∧ (closeFact step (gateState "h0") 300 [] []).tasks = [gateInput, rejoinedMerge] ∧
      ∀ reaches, Progressing reaches (closeFact step (gateState "h0") 300 [] []) := by
  have hl : (closeFact step (gateState "h0") 300 [] []).tasks = [gateInput, rejoinedMerge] := by decide +kernel
  refine ⟨by inv_dec gateRank, hl, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step (gateState "h0") 300 [] []) rejoinedMerge :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  intro _ x ⟨hx, _⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · refine NextMove.waitsOn (u := rejoinedMerge) (Or.inl (by decide +kernel)) ?_ hm
    exact WaitsFor.attester (x := "t") (by rw [hl]; decide +kernel) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)
  · exact hm

/-- Task `t` after its return: it runs again at its implementation, its old pass at `h0` kept. -/
def returnedInput : Task :=
  { gateInput with
    state := TaskRunning, pass := 1, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:t", head := "h0" }] }

/-- The state after the read answer that followed `t`'s return: `t`'s start is owed (entry 2); `m` still waits at its
gate, its joined inputs the read's answer (its own head `hm`, and `t` at `h0`, the head its join and review read). -/
def readAfterReturn : State :=
  { gateState "h0" with
    tasks := [returnedInput, gateMerge "h0"], lastEffect := 1,
    owed := [{ effect := 1, claim := "i", task := "t", place := 1, role := Implementer, entry := 2 }],
    entries := [{ role := Implementer, entry := 2 }] }

/-- **A read answered after its task's need returned (`ReadAnsweredAfterReturn`) is no finding.** The history: (1) the
merge task `m`'s read is due and the settle asks it (`queueAttestationRead`); (2) `m`'s need `t` returns, so the read
is no longer due; (3) the outbox answers it anyway (`local-notes/go-writes.md` §7 checks the task's state, attempt and
run, not its needs), writing `m`'s joined inputs as read, `t` at `h0`. That state and its close keep the invariant,
and every open task has a next move: `t` waits for nothing with its start owed (M1), and `m` waits on its need `t`
(M6). When `t` passes again at `h1`, `m`'s join reads `t` at `h0` and is stale, so the settle rejoins `m` (M5): that is
`gateState "h0"`, `gate_stale_control`. -/
theorem read_after_return_control :
    Inv readAfterReturn ∧ Inv (closeFact step readAfterReturn 300 [] []) ∧
      ∀ reaches, Progressing reaches (closeFact step readAfterReturn 300 [] []) := by
  have hc : closeFact step readAfterReturn 300 [] [] = readAfterReturn := by decide +kernel
  rw [hc]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, fun reaches => ?_⟩
  have ht : NextMove reaches readAfterReturn returnedInput := NextMove.owed (by decide +kernel) (by decide +kernel)
  intro _ x ⟨hx, _⟩
  have hl : readAfterReturn.tasks = [returnedInput, gateMerge "h0"] := rfl
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · exact ht
  · exact NextMove.waitsOn (u := returnedInput) (Or.inr (by decide +kernel))
      (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ht

/-! ## An approval that is not at the head: the copy enters the review again -/

/-- Task `d` implements and is done. -/
def doneInput : Task :=
  { (default : Task) with id := "d", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hd", joinedHead := "hd" }

/-- The merge task `m` needs `d`; it waits at its merge's gate at its review, place 1, joined at `h1` (its own head's
read stands, and `d` at `hd`); its own pull request has no recorded state and stands at `h2`. -/
def approvedMerge : Task :=
  { (default : Task) with
    id := "m", line := [reviewPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["d"], joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }],
    pullHead := "h2" }

/-- The run of `m`'s review, entry 1, stands in the generation's runs. -/
def reviewRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "r", entry := 1, given := true,
                         phase := Reviewing }

/-- `m`'s review row is completed and approved at `h1`. -/
def approvalBehind : State :=
  { (default : State) with
    generation := 1, attests := true, tasks := [doneInput, approvedMerge], runs := [reviewRun], runningAgentsKnown := true,
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "h1",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1" } }] }

/-- `m` needs `d`. -/
def approvedRank (x : String) : Nat := if x = "m" then 1 else 0

/-- **The state the finding `ApprovalNotAtHead` named now moves** (R13's stale-pass rerun, LEGION 2026-12-18 08:34Z,
`reenterReview`). The merge task `m` waits at its gate at its review, its row approved at `h1` while its own pull
request stands at `h2`: the settle enters its review again, so `m` runs there waiting for nothing, its reviewer's
start owed (M1); `d` is done. Before the decision the close changed nothing and `m` had no next move
(`cx_approvalNotAtHead` at `infra-6532/progress` da0c2cae). -/
theorem approvalBehind_control :
    Inv approvalBehind ∧ ((closeFact step approvalBehind 300 [] []).tasks.getD 1 default).wait = "" ∧
      ∀ reaches, Progressing reaches (closeFact step approvalBehind 300 [] []) := by
  refine ⟨by inv_dec approvedRank, by decide +kernel, fun reaches => ?_⟩
  exact progressing_two (by decide +kernel) (fun hF => absurd hF (by decide +kernel))
    fun _ => NextMove.owed (by decide +kernel) (by decide +kernel)

/-! ## An unreadable merge that implements nothing: the copy rejoins it -/

/-- The merge task `m` implements nothing; it waits at its merge's gate at its test, place 1, whose row passed; it
needs nothing, no read of its own head stands. -/
def unreadMerge : Task :=
  { (default : Task) with
    id := "m", line := [testPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation }

def testerRow : Row := { (default : Row) with task := "m", place := 1, role := Tester, completed := 5, verdict := VerdictPass }

/-- Generation 4, after a re-admission: no run of the generation stands at `m`'s place. -/
def unreadableGate : State :=
  { (default : State) with
    attests := true, generation := 4, tasks := [unreadMerge], runningAgentsKnown := true, rows := [testerRow] }

/-- **The state the finding `GateUnreadable` named now moves** (LEGION 2026-12-18 08:34Z, `GateUnreadRules`). The merge
task `m` implements nothing and waits at its gate; its needs are done, no read of its own head stands, and no run of
the generation stands at its place: the settle's last pass rejoins it (`rejoinsUnread`), so it waits for its join
(M5). Before the decision the close changed nothing and `m` had no next move (`cx_gateUnreadable` at
`infra-6532/progress` da0c2cae). -/
theorem unreadableGate_control :
    Inv unreadableGate ∧ ((closeFact step unreadableGate 300 [] []).tasks.getD 0 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step unreadableGate 300 [] []) := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, fun reaches => ?_⟩
  exact progressing_one (by decide +kernel) fun _ => NextMove.join (by decide +kernel) (by decide +kernel)

/-! ## A wait for attestation at a step whose work does not stand (`WorkNotStanding`) -/

/-- Task `a` implements and is done at `h1`. -/
def doneImpl : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h1", joinedHead := "h1" }

/-- Task `w` implements nothing; it needs `a` and waits for its attestation at its test, place 1, whose row is not
written. -/
def unstoodWait : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"] }

def workUnstood : State :=
  { (default : State) with generation := 1, attests := true, tasks := [doneImpl, unstoodWait], runningAgentsKnown := true }

/-- `w` needs `a`. -/
def unstoodRank (x : String) : Nat := if x = "w" then 1 else 0

/-- **The state the finding `WorkNotStanding` named, of a task that implements nothing and is not on main, now moves**
(LEGION 2026-12-18 08:34Z, item (9); `ReviewHandler.sheet_state_moves` reads the same state). Task `w` implements
nothing and waits for its attestation at its test, its input `a` done, while its row there is not completed and holds
no approval: the settle rejoins it (`unstood`, `Step.lean:509-512`), so it waits for its join (M5); `a` is done. Before
the decision the close changed nothing and `w` had no next move (`cx_workNotStanding` at `infra-6532/progress`
da0c2cae). -/
theorem workUnstood_control :
    Inv workUnstood ∧ ((closeFact step workUnstood 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step workUnstood 300 [] []) := by
  refine ⟨by inv_dec unstoodRank, by decide +kernel, fun reaches => ?_⟩
  exact progressing_two (by decide +kernel) (fun hF => absurd hF (by decide +kernel))
    fun _ => NextMove.join (by decide +kernel) (by decide +kernel)

/-- Task `a` implements at place 1, reviews at place 2 (attesting) and merges at place 3; it waits for its attestation
at its review, joined at `ha`, the read of its own head standing (it compared no input); its reviewer's row is not
written. -/
def implWaits : Task :=
  { (default : Task) with
    id := "a", line := [implStep, reviewStep, mergeStep], «at» := 2, state := TaskRunning, wait := WaitAttestation,
    joinedHead := "ha", joinedInputs := [{ key := "head:a", head := "ha" }], readComparedKnown := true }

def implUnstood : State :=
  { (default : State) with
    generation := 1, attests := true, owner := "L-1/architect", tasks := [implWaits], runningAgentsKnown := true }

/-- The close leaves `implUnstood` as it is. -/
theorem implUnstood_close : closeFact step implUnstood 300 [] [] = implUnstood := by decide +kernel

/-- **Invariant gap (a wait whose work does not stand, of a task that implements).** Task `a` implements and waits for
its attestation at its review, the read of its own head standing, while its reviewer's row is not completed and holds
no approval. The close changes nothing (`implUnstood_close`): the settle's rejoin of a wait whose work does not stand
takes only an attester that implements nothing (`Step.lean:509-512`), so the settle skips `a` (`Step.lean:513-514`), and
`returnLacking` does not return it (its read stands and lacks nothing, its pull request did not move). `a`'s read is not
due (its head is read) and it waits for no task. Whether a fact reaches it is not read here: a report completes the
row of the place it reports, and the engine's review handler (`ReviewHandler.lean`) writes a decision on a row no
report completed. -/
theorem cx_workNotStandingImpl :
    Inv implUnstood ∧ Inv (closeFact step implUnstood 300 [] []) ∧ CloseOK step 300 [] [] implUnstood ∧
      Kept (closeFact step implUnstood 300 [] []) ∧ WorkNotStanding (closeFact step implUnstood 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step implUnstood 300 [] []) := by
  rw [implUnstood_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by kept_dec, by decide +kernel, ?_⟩
  exact not_progressing_of (t := implWaits) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- The merge task `m` implements nothing; it waits for its attestation at its test, place 1, its own pull request
merged to main (so its work is on main); its tester's row is not written, and no read of its own head stands. -/
def mainWaits : Task :=
  { (default : Task) with
    id := "m", line := [testStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    pullState := PullRequestMerged, pullHead := "hm" }

def mainUnstood : State :=
  { (default : State) with
    generation := 1, attests := true, owner := "L-1/architect", tasks := [mainWaits], runningAgentsKnown := true }

/-- **The state `cx_workNotStandingMain` named now moves** (LEGION 2026-12-19 02:28:59Z: the settle's rejoin of a wait
whose work does not stand takes an attester that implements nothing, on main or not). The merge task `m` implements
nothing, its own pull request merged to main, and waits for its attestation at its test, whose row is not completed and
holds no approval: the settle rejoins it, so it waits for its join (M5). Before the decision the close changed nothing
and `m` had no next move (`cx_workNotStandingMain` at `infra-6532/progress-b` 35ed9316). -/
theorem mainUnstood_control :
    Inv mainUnstood ∧ ((closeFact step mainUnstood 300 [] []).tasks.getD 0 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step mainUnstood 300 [] []) := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, fun reaches => ?_⟩
  exact progressing_one (by decide +kernel) fun _ => NextMove.join (by decide +kernel) (by decide +kernel)

/-! ## The close's part is false over the copy -/

/-- **`CloseProgress step` is false**: the merge at rest while the issue holds no pull request
(`cx_mergeAtClosedPull`), at the close with no engine acts (`mid = post = []`). -/
theorem closeProgress_false : ¬ CloseProgress step := by
  intro h
  obtain ⟨h0, h1, hC, -, -, hP⟩ := cx_mergeAtClosedPull
  exact hP (h (fun _ => True) mergeAtRest 300 [] [] h0 h1 hC (fun _ _ _ => trivial))

/-! ## The axioms check -/

/-- info: 'Workflow.Progress.Close.Cx.no_move_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_move_all
/-- info: 'Workflow.Progress.Close.Cx.idle_merge_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms idle_merge_no_move
/-- info: 'Workflow.Progress.Close.Cx.cx_mergeAtClosedPull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mergeAtClosedPull
/-- info: 'Workflow.Progress.Close.Cx.merger_report_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_report_refused
/-- info: 'Workflow.Progress.Close.Cx.pullCleared_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullCleared_write
/-- info: 'Workflow.Progress.Close.Cx.fact_mergeAtClosedPull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_mergeAtClosedPull
/-- info: 'Workflow.Progress.Close.Cx.gitHub_clear_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gitHub_clear_refused
/-- info: 'Workflow.Progress.Close.Cx.pullMoved_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullMoved_control
/-- info: 'Workflow.Progress.Close.Cx.pullMoved_answer_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullMoved_answer_refused
/-- info: 'Workflow.Progress.Close.Cx.testerOnMain_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms testerOnMain_control
/-- info: 'Workflow.Progress.Close.Cx.passedOnMain_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passedOnMain_control
/-- info: 'Workflow.Progress.Close.Cx.cx_finishedAttesterVerifying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_finishedAttesterVerifying
/-- info: 'Workflow.Progress.Close.Cx.cx_ownAttestationStale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_ownAttestationStale
/-- info: 'Workflow.Progress.Close.Cx.gate_cycle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_cycle
/-- info: 'Workflow.Progress.Close.Cx.gate_no_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_no_moves
/-- info: 'Workflow.Progress.Close.Cx.gate_rerun_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_rerun_control
/-- info: 'Workflow.Progress.Close.Cx.gate_stale_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_stale_control
/-- info: 'Workflow.Progress.Close.Cx.read_after_return_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms read_after_return_control
/-- info: 'Workflow.Progress.Close.Cx.approvalBehind_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms approvalBehind_control
/-- info: 'Workflow.Progress.Close.Cx.unreadableGate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unreadableGate_control
/-- info: 'Workflow.Progress.Close.Cx.workUnstood_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workUnstood_control
/-- info: 'Workflow.Progress.Close.Cx.cx_workNotStandingImpl' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_workNotStandingImpl
/-- info: 'Workflow.Progress.Close.Cx.mainUnstood_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mainUnstood_control
/-- info: 'Workflow.Progress.Close.Cx.closeProgress_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgress_false

end Cx
end Close
end Progress
end Workflow
