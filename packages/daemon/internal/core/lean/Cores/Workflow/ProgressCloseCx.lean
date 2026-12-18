import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressWhole

/-!
# The close of a fact against progress: a state for each finding `ProgressClose.lean` names (INFRA-6532)

`CloseProgress step` (`ProgressWhole.lean`) is false over the copy. For each finding below this file gives a concrete
state `s` and the close at time 300 with no engine acts between its events (`closeFact step s 300 []`, `mid = []`:
`Settle`, then `AgentAvailable` at the issue's generation) such that `s` and the close's result keep the invariant
(`Inv`), the close meets its contract (`CloseOK step 300 [] s`: both events of the close mint ids above 0), the result
is in the finding's configuration, and the issue, which wants agents, has an open task with no next move
(`¬ Progressing`). Every state is decided by the kernel (`decide +kernel`); the needs' rank is given where a task needs
another.

- `cx_mergeAtClosedPull`: the merge at rest while the issue holds no pull request (neither open, merged nor closed).
  `fact_mergeAtClosedPull` reaches it by one fact, the merger's report, from a state with a next move (M3), so
  `factKeepsProgress_false : ¬ FactKeepsProgress step`.
- `cx_pullMovedAfterPass`, `cx_finishedAttesterOnMain` (a done attester on main, which the rerun of done attesters
  skips), `cx_ownAttestationStale` (one implementing task, which the stale-evidence rerun skips),
  `cx_approvalNotAtHead`, `cx_gateUnreadable`, `cx_workNotStanding`.
  `ProgressCloseCx3.lean` holds the other cases the rerun leaves (an attester that implements and failed itself, one
  on main, a current pass with no read head).
- One fact from a state with a next move reaches each of these: `fact_pullMovedAfterPass` and
  `fact_approvalNotAtHead` (the answer of a read that was due, M4), `fact_gateUnreadable` (a re-admission, from M4).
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
instance (s : State) : Decidable (IdsRoom s) := by unfold IdsRoom; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s s' : State) : Decidable (Readmitted s s') := by unfold Readmitted; infer_instance
instance (s : State) (t : Task) : Decidable (MergeAtClosedPull s t) := by unfold MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (NoMergeAtClosedPull s) := by unfold NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (InputsHeaded s t) := by unfold InputsHeaded; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnstood s t) := by unfold WorkUnstood; infer_instance
instance (s : State) (t : Task) : Decidable (GateOpens s t) := by unfold GateOpens; infer_instance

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

/-- The close with no engine acts between its events (`mid = []`) meets its contract where its `Settle` and its
`AgentAvailable` each mint ids above 0. -/
theorem closeOK_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    CloseOK step tm [] s :=
  ⟨h1, rfl, h2⟩

/-! ## Reading no next move -/

/-- No task of `s` has a next move where no task of `s` waits for nothing, for its agent or for a join, or has its
read due: every case but M6 needs one of these of its own task (`needsWait` and `startReady` need it unstarted, so
idle), and M6 needs a next move of another task of `s`. By induction on `NextMove`, so a cycle of waits (M6) has no
next move. -/
theorem no_move_all {reaches : Notice → Prop} {s : State}
    (h : ∀ x ∈ s.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
      ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue s x)) :
    ∀ x, NextMove reaches s x → x ∉ s.tasks := by
  intro x hx
  induction hx with
  | owed hi _ => exact fun hm => (h _ hm).1 hi
  | held _ hs hw => exact fun hm => (h _ hm).2.1 ⟨hs, hw⟩
  | report hi _ => exact fun hm => (h _ hm).1 hi
  | read ha hr => exact fun hm => (h _ hm).2.2.2 ⟨ha, hr⟩
  | join hs hw => exact fun hm => (h _ hm).2.2.1 ⟨hs, hw⟩
  | waitsOn _ hw _ ih => exact fun _ => ih hw.mem
  | notice _ hn _ => exact fun hm => by cases hn <;> exact (h _ hm).1 ‹Idle _›
  | mergeQueued hq => exact fun hm => (h _ hm).1 hq.1
  | needsWait hu => exact fun hm => (h _ hm).1 hu.idle
  | startReady hu => exact fun hm => (h _ hm).1 hu.idle

/-- A task idle at its merge has no next move where no start is owed to it, its run's report is not owed, and the
issue's own pull request is neither open, nor merged, nor closed: M7's notices need another phase or a merged or closed
pull request, M8 an open one, and M6 for an unstarted task and M9 need it at place 0, where no step, so no merge,
stands. -/
theorem idle_merge_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hM : phaseAt t = Merging) (hOp : s.pullRequest.state ≠ PullRequestOpen)
    (hMg : s.pullRequest.state ≠ PullRequestMerged) (hCl : s.pullRequest.state ≠ PullRequestClosed) :
    ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ hr => exact hR hr
  | read ha _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hnp ha
    · exact hna ha.2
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

/-- After it reported: the merger's row of place 1 is completed at 200 with the report's claim, commit and record, the
report's key is spent, and the issue moved at 200 (what `report` writes, `fact_mergeAtClosedPull`). -/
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

/-- The fact: the merger's report at 200, then the close at 300 with no engine acts. -/
def mergeFact : List Act := [.event (NewReport 200 mergerReport)]

/-- The close leaves the merge at rest as it is. -/
theorem mergeAtRest_close : closeFact step mergeAtRest 300 [] = mergeAtRest := by decide +kernel

/-- **Copy defect (the merge at rest on a pull request the record does not hold).** Task `m` stands idle at its merge,
the merger's run is open at that place in the generation, its row is completed, and the issue's own pull request is
neither open, nor merged, nor closed. The close changes nothing: the settle keeps the run (its task stands idle at its
place, `runOver`), no pass of the settle moves a task idle at its merge, and no agent waits. No case of `NextMove` reads
the configuration: the report is taken (M3 needs it owed), M8 needs the pull request open, M7's merge notices need it
merged, and its close notice (`NoticeOwed.pullRequestClosed`, LEGION 2026-12-18 08:34Z) needs it closed. A fact reaches
it: `fact_mergeAtClosedPull`, the merger's report, which `report` takes and which moves nothing (`Step.lean:673-690`
has no branch for `Merging`). Whether the engine can stand a task at its merge while the issue holds no pull request is
read from no Go code here. -/
theorem cx_mergeAtClosedPull :
    Inv mergeAtRest ∧ Inv (closeFact step mergeAtRest 300 []) ∧ CloseOK step 300 [] mergeAtRest ∧
      ¬ NoMergeAtClosedPull (closeFact step mergeAtRest 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step mergeAtRest 300 []) := by
  rw [mergeAtRest_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, ?_⟩
  exact not_progressing_of (t := mergeTask) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The fact that leaves the merge at rest.** From `mergeOwed`, which keeps the invariant and where task `m` has M3
(its report is owed), the merger's report meets the fact's contract (`FactActs`); `report` takes it (the row is
completed at 200, no effect) and moves nothing, and the close leaves `mergeAtRest`, where `m` has no next move. -/
theorem fact_mergeAtClosedPull :
    Inv mergeOwed ∧ NextMove (fun _ => True) mergeOwed mergeTask ∧ FactActs step 300 [] mergeOwed [] mergeFact ∧
      factOf step mergeOwed mergeFact 300 [] = mergeAtRest ∧
      ¬ NoMergeAtClosedPull (factOf step mergeOwed mergeFact 300 []) ∧
      ¬ Progressing (fun _ => True) (factOf step mergeOwed mergeFact 300 []) := by
  have hf : factOf step mergeOwed mergeFact 300 [] = mergeAtRest := by decide +kernel
  refine ⟨by inv_dec (fun _ => 0), NextMove.report (by decide +kernel) (by decide +kernel), ?_, hf, ?_, ?_⟩
  · simp only [mergeFact, FactActs, ActsOK, CloseOK]
    decide +kernel
  · rw [hf, ← mergeAtRest_close]; exact cx_mergeAtClosedPull.2.2.2.1
  · rw [hf, ← mergeAtRest_close]; exact cx_mergeAtClosedPull.2.2.2.2

/-- **Progress over a fact is false over the copy**: the merger's report while the issue holds no pull request
(`fact_mergeAtClosedPull`), its close with no engine acts (`mid = []`). -/
theorem factKeepsProgress_false : ¬ FactKeepsProgress step := by
  intro h
  obtain ⟨hI, -, hF, -, -, hP⟩ := fact_mergeAtClosedPull
  exact hP (h (fun _ => True) mergeOwed mergeFact 300 [] hI hF (fun _ _ _ => trivial)).2

/-! ## A pull request that moved after the pass (`PullMovedAfterPass`) -/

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
  { (default : State) with attests := true, tasks := [movedTask], runs := [implRun], runningAgentsKnown := true }

/-- Before the read of `a`'s head is answered: `a`'s read is due (M4), the settle asked it (`finishPass`). -/
def pullMovedUnread : State := { pullMoved with tasks := [{ movedTask with joinedInputs := [] }] }

/-- The fact: the answer of the read of `a`'s head `h1`, then the close with no engine acts. -/
def movedFact : List Act :=
  [.write (withTask pullMovedUnread 0
    { (pullMovedUnread.tasks.getD 0 default) with joinedInputs := [{ key := "head:a", head := "h1" }] })]

theorem pullMoved_close : closeFact step pullMoved 300 [] = pullMoved := by decide +kernel

/-- **Copy defect (a pull request that moved after the pass).** Task `a` passed at `h1` and its own head's read stands,
while its own pull request is open at `h2`. The close changes nothing: `finishAttested` skips `a`
(`passedHeadCurrent` is false), the settle's loop skips a passed task that implements, and `returnLacking` returns it
neither for a lacking read (the read stands and lacks nothing) nor as unreadable (the read stands). A fact reaches it:
`fact_pullMovedAfterPass`, the answer of the read of `a`'s head after its pull request moved to `h2`; the GitHub write
of `a`'s own pull request at a new head (`EngineWrite.gitHub`) after the read is answered reaches it as well (read
from the code, not built here). -/
theorem cx_pullMovedAfterPass :
    Inv pullMoved ∧ Inv (closeFact step pullMoved 300 []) ∧ CloseOK step 300 [] pullMoved ∧
      PullMovedAfterPass (closeFact step pullMoved 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step pullMoved 300 []) := by
  rw [pullMoved_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨movedTask, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩, ?_⟩
  exact not_progressing_of (t := movedTask) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **The fact that leaves the pull request moved.** From `pullMovedUnread`, which keeps the invariant and where `a`'s
read is due (M4), the answer of that read (`EngineWrite.readAnswer`) meets the fact's contract, and the close leaves
`pullMoved`, where `a` has no next move. -/
theorem fact_pullMovedAfterPass :
    Inv pullMovedUnread ∧ NextMove (fun _ => True) pullMovedUnread (pullMovedUnread.tasks.getD 0 default) ∧
      FactActs step 300 [] pullMovedUnread [] movedFact ∧ factOf step pullMovedUnread movedFact 300 [] = pullMoved ∧
      ¬ Progressing (fun _ => True) (factOf step pullMovedUnread movedFact 300 []) := by
  have hf : factOf step pullMovedUnread movedFact 300 [] = pullMoved := by decide +kernel
  refine ⟨by inv_dec (fun _ => 0), NextMove.read (by decide +kernel) (by decide +kernel), ?_, hf, ?_⟩
  · simp only [movedFact, FactActs, ActsOK, CloseOK, true_and]
    exact ⟨[], [], EngineWrite.readAnswer _ _ _ (by decide +kernel) (by decide +kernel) (by decide +kernel),
      by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel⟩
  · rw [hf, ← pullMoved_close]; exact cx_pullMovedAfterPass.2.2.2.2

/-! ## An attester finished before its input passed again (`FinishedAttesterUncovered`) -/

/-- Task `a` implements and passed again at `h1`, its own head read. -/
def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }] }

/-- Task `b`, `a`'s tester, is done, and its last passed head is on main (`passedHeadOnMain`, the engine's ancestry
read). -/
def mainTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }], passedHeadOnMain := true }

/-- `b`'s evidence attests `a` at `h0`. -/
def testerOnMain : State :=
  { (default : State) with
    attests := true, tasks := [inputAgain, mainTester], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- `b` needs `a`. -/
def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **A done attester on main whose evidence went stale.** Task `a` passed again at `h1`; its tester `b` is done, its
last passed head on main, and attests `a` at `h0`; `b`'s one input `a` passed its steps, so `a` waits for no input
through `b` (`WaitsFor.throughFinished` needs one that has not passed). The close changes nothing: `finishAttested`
skips `a` (`taskAttested` reaches `b`, which does not cover `a` at `h1`), the settle's rerun of a done attester whose
evidence is stale (LEGION 2026-12-18 08:34Z, `RejoinsIdle`) skips `b` because its work is on main (`onMain`), and
`returnLacking` does not return `a` (its read stands and lacks nothing). `WaitsFor.attester` needs the attester open,
so `a` has no next move. The same state with `b` not on main was this finding's witness until the rerun covered done
attesters: the copy now rejoins that `b` (planted against the old settle in `Faults/FinishedAttesterUncovered.lean`).
Whether a fact reaches this one is read from the code, not built: the engine's ancestry read sets `b`'s
`passedHeadOnMain` (`EngineWrite.ancestry`), and a later failure that names `a` returns it while its own work is not on
main (`revocable`). -/
theorem cx_finishedAttesterOnMain :
    Inv testerOnMain ∧ Inv (closeFact step testerOnMain 300 []) ∧ CloseOK step 300 [] testerOnMain ∧
      FinishedAttesterUncovered (closeFact step testerOnMain 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step testerOnMain 300 []) := by
  have hc : closeFact step testerOnMain 300 [] = testerOnMain := by decide +kernel
  rw [hc]
  refine ⟨by inv_dec testerRank, by inv_dec testerRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨inputAgain, mainTester, "a", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩, ?_⟩
  exact not_progressing_of (t := inputAgain) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## An attestation that went stale (`OwnAttestationStale`) -/

/-- Task `a` implements at place 1 and attests itself at its test, place 2; it passed, at `h1`, its own head read;
its test's evidence attests `a` at `h0`. -/
def staleSelf : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }] }

def selfStale : State :=
  { (default : State) with
    attests := true, tasks := [staleSelf], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- The close leaves `selfStale` as it is. -/
theorem selfStale_close : closeFact step selfStale 300 [] = selfStale := by decide +kernel

/-- **Invariant gap (one implementing task whose own attestation went stale).** Task `a` passed at `h1`, its own head
read, while its own test's evidence attests it at `h0`. The close changes nothing (`selfStale_close`): `finishAttested`
skips `a` (its own attestation is not covered), the stale-evidence rerun skips it because it implements (`RerunSkips`;
`rejoinAttester` returns at once for a task that implements), and `returnLacking` does not return it (its read stands,
and `containsAttestationHeads` reads only the evidence of `a`'s implementation inputs, of which it has none). Facts the
copy's contract accepts reach it only through two acts wider than the Go: a re-admission that carries an owed start
with no open run, and an open run in no run row, so the report of `a`'s test writes its pass at entry 0 and
`putAttestation` keeps the older pass. No run of the engine reaches it; the invariant that excludes it is that each
passed implementing task holds its own current pass at each attesting place, which the copy keeps by hypothesis, read
from the code (`a`'s own report is the only writer of that row and writes `a`'s current passed head). -/
theorem cx_ownAttestationStale :
    Inv selfStale ∧ Inv (closeFact step selfStale 300 []) ∧ CloseOK step 300 [] selfStale ∧
      OwnAttestationStale (closeFact step selfStale 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step selfStale 300 []) := by
  rw [selfStale_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, ?_⟩
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- Task `t` implements and passed again at `h1`, the read of its own head `h1` standing. -/
def gateInput : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:t", head := "h1" }] }

/-- The merge task `m` needs `t`; it waits at its merge's gate at its review, place 1, joined at `hm` with the inputs
`joined` (the read of its own head `hm`, and `t`). -/
def gateMerge (joined : String) : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["t"], joinedHead := "hm", joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := joined }],
    pullHead := "hm" }

/-- `m`'s review completed and approved at its pull request's head `hm`, and attested `t` at `h0`. -/
def gateState (joined : String) : State :=
  { (default : State) with
    attests := true, owner := "L-1/architect", tasks := [gateInput, gateMerge joined], runningAgentsKnown := true,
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
(M5), and `t` waits for its attester `m` (M6). The same deadlock with `m` on main, which the rerun skips, stays
(`ProgressCloseCx3.cx_mainGate`). -/
theorem gate_rerun_control :
    Inv gateDeadlock ∧ (closeFact step gateDeadlock 300 []).tasks = [gateInput, rerunMerge] ∧
      ∀ reaches, Progressing reaches (closeFact step gateDeadlock 300 []) := by
  have hl : (closeFact step gateDeadlock 300 []).tasks = [gateInput, rerunMerge] := by decide +kernel
  refine ⟨by inv_dec gateRank, hl, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step gateDeadlock 300 []) rerunMerge :=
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
    Inv (gateState "h0") ∧ (closeFact step (gateState "h0") 300 []).tasks = [gateInput, rejoinedMerge] ∧
      ∀ reaches, Progressing reaches (closeFact step (gateState "h0") 300 []) := by
  have hl : (closeFact step (gateState "h0") 300 []).tasks = [gateInput, rejoinedMerge] := by decide +kernel
  refine ⟨by inv_dec gateRank, hl, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step (gateState "h0") 300 []) rejoinedMerge :=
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
    Inv readAfterReturn ∧ Inv (closeFact step readAfterReturn 300 []) ∧
      ∀ reaches, Progressing reaches (closeFact step readAfterReturn 300 []) := by
  have hc : closeFact step readAfterReturn 300 [] = readAfterReturn := by decide +kernel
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

/-! ## An approval that is not at the head (`ApprovalNotAtHead`) -/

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
    attests := true, tasks := [doneInput, approvedMerge], runs := [reviewRun], runningAgentsKnown := true,
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "h1",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1" } }] }

/-- Before the read of `m`'s head `h1` is answered: `m`'s read is due (M4), asked when `m` reached its gate
(`mergeAttested`). -/
def approvalUnread : State :=
  { approvalBehind with tasks := [doneInput, { approvedMerge with joinedInputs := [{ key := "d", head := "hd" }] }] }

/-- The fact: the answer of the read of `m`'s head `h1`, then the close. -/
def approvalReadFact : List Act :=
  [.write (withTask approvalUnread 1
    { (approvalUnread.tasks.getD 1 default) with
      joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }] })]

/-- `m` needs `d`. -/
def approvedRank (x : String) : Nat := if x = "m" then 1 else 0

theorem approvalBehind_close : closeFact step approvalBehind 300 [] = approvalBehind := by decide +kernel

/-- **Copy defect (an approval that is not at the head).** The merge task `m` waits at its gate at its review; every
other task is done; its row is approved at `h1` while its own pull request stands at `h2` with no recorded state; its
own head is read. Its gate reads open (`approvalBehind_gateOpens`: `passedHeadCurrent` ignores the pull head where its
state is empty), but the close changes nothing: the settle's loop finds `m`'s work standing and its join current, and
skips it since its review holds no approval at its pull request's head (`Step.lean:479-481`); `returnLacking` returns
no task that implements nothing and is read. No step asks a review of `h2`: the review step does not run while `m`
waits. A fact reaches it: `fact_approvalNotAtHead`, the answer of the read of `m`'s head, which leaves `m` no move. -/
theorem cx_approvalNotAtHead :
    Inv approvalBehind ∧ Inv (closeFact step approvalBehind 300 []) ∧ CloseOK step 300 [] approvalBehind ∧
      ApprovalNotAtHead (closeFact step approvalBehind 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step approvalBehind 300 []) := by
  rw [approvalBehind_close]
  refine ⟨by inv_dec approvedRank, by inv_dec approvedRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨approvedMerge, by decide +kernel, by decide +kernel⟩, ?_⟩
  exact not_progressing_of (t := approvedMerge) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- The gate of `approvalBehind` reads open on the close's result. -/
theorem approvalBehind_gateOpens : GateOpens (closeFact step approvalBehind 300 []) approvedMerge := by
  decide +kernel

/-- **The fact that leaves the approval behind the head.** From `approvalUnread`, which keeps the invariant and where
`m`'s read is due (M4), the answer of that read (`EngineWrite.readAnswer`) meets the fact's contract, and the close
leaves `approvalBehind`, where `m` has no next move. -/
theorem fact_approvalNotAtHead :
    Inv approvalUnread ∧ NextMove (fun _ => True) approvalUnread (approvalUnread.tasks.getD 1 default) ∧
      FactActs step 300 [] approvalUnread [] approvalReadFact ∧
      factOf step approvalUnread approvalReadFact 300 [] = approvalBehind ∧
      ¬ Progressing (fun _ => True) (factOf step approvalUnread approvalReadFact 300 []) := by
  have hf : factOf step approvalUnread approvalReadFact 300 [] = approvalBehind := by decide +kernel
  refine ⟨by inv_dec approvedRank, NextMove.read (by decide +kernel) (by decide +kernel), ?_, hf, ?_⟩
  · simp only [approvalReadFact, FactActs, ActsOK, CloseOK, true_and]
    exact ⟨[], [], EngineWrite.readAnswer _ _ _ (by decide +kernel) (by decide +kernel) (by decide +kernel),
      by contract_dec approvedRank, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · rw [hf, ← approvalBehind_close]; exact cx_approvalNotAtHead.2.2.2.2

/-! ## An unreadable merge that implements nothing (`GateUnreadable`) -/

/-- The merge task `m` implements nothing; it waits at its merge's gate at its test, place 1, whose row passed; it
needs nothing, no read of its own head stands. -/
def unreadMerge : Task :=
  { (default : Task) with
    id := "m", line := [testPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation }

def testerRow : Row := { (default : Row) with task := "m", place := 1, role := Tester, completed := 5, verdict := VerdictPass }

/-- Generation 3: the run of `m`'s test, entry 1, stands in the generation's runs. -/
def readableGate : State :=
  { (default : State) with
    attests := true, generation := 3, tasks := [unreadMerge], runningAgentsKnown := true, rows := [testerRow],
    runs := [{ (default : Run) with task := "m", place := 1, role := Tester, claim := "t", entry := 1, given := true,
                                    phase := Testing }] }

/-- Generation 4, after a re-admission: no run of the generation stands. -/
def unreadableGate : State := { readableGate with generation := 4, runs := [] }

/-- The close leaves the unreadable gate as it is. -/
theorem unreadableGate_close : closeFact step unreadableGate 300 [] = unreadableGate := by decide +kernel

/-- **Copy defect (an unreadable merge that implements nothing).** The merge task `m` implements nothing and waits at
its gate; its needs are done, no read of its own head stands, and no run of the generation stands at its place. The
close changes nothing: the settle's loop moves `m` on (its work stands, its join is current, its test is no review),
`mergeAttested` asks no read (no run names its entry, `queueAttestationRead`) and stays shut (`passedHeadCurrent` is
false), and `returnLacking` returns only a task that implements and rejoins only a passed one. M4 needs a run. A fact
reaches it: `fact_gateUnreadable`, a re-admission (`EngineWrite.readmit`: the runs of the old generation are not the
new one's). -/
theorem cx_gateUnreadable :
    Inv unreadableGate ∧ Inv (closeFact step unreadableGate 300 []) ∧ CloseOK step 300 [] unreadableGate ∧
      GateUnreadable (closeFact step unreadableGate 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step unreadableGate 300 []) := by
  rw [unreadableGate_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨unreadMerge, by decide +kernel, by decide +kernel⟩, ?_⟩
  exact not_progressing_of (t := unreadMerge) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- The fact: the re-admission into generation 4, then the close at 300 with no engine acts. -/
def readmitFact : List Act := [.write unreadableGate]

/-- **The fact that leaves the gate unreadable.** From `readableGate`, which keeps the invariant and where `m`'s read is
due (M4: its run stands at its place), the re-admission into generation 4 meets the fact's contract (it leaves no start
owed: `m` waits for its attestation), and the close leaves `unreadableGate`, where `m` has no next move. -/
theorem fact_gateUnreadable :
    Inv readableGate ∧ NextMove (fun _ => True) readableGate unreadMerge ∧
      FactActs step 300 [] readableGate [] readmitFact ∧ factOf step readableGate readmitFact 300 [] = unreadableGate ∧
      ¬ Progressing (fun _ => True) (factOf step readableGate readmitFact 300 []) := by
  have hf : factOf step readableGate readmitFact 300 [] = unreadableGate := by decide +kernel
  refine ⟨by inv_dec (fun _ => 0), NextMove.read (by decide +kernel) (by decide +kernel), ?_, hf, ?_⟩
  · simp only [readmitFact, FactActs, ActsOK, CloseOK, true_and]
    exact ⟨handOffs unreadableGate, [], EngineWrite.readmit _ _ (by decide +kernel), by contract_dec (fun _ => 0),
      by decide +kernel, by decide +kernel, by decide +kernel⟩
  · rw [hf, ← unreadableGate_close]; exact cx_gateUnreadable.2.2.2.2

/-! ## A wait for attestation at a step whose work does not stand (`WorkNotStanding`) -/

/-- Task `a` implements and is done at `h1`. -/
def doneImpl : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h1", joinedHead := "h1" }

/-- Task `w` implements nothing; it needs `a` and waits for its attestation at its test, place 1, whose row is not
written. -/
def unstoodWait : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"] }

def workUnstood : State := { (default : State) with attests := true, tasks := [doneImpl, unstoodWait], runningAgentsKnown := true }

/-- `w` needs `a`. -/
def unstoodRank (x : String) : Nat := if x = "w" then 1 else 0

/-- **Invariant gap (a wait for attestation at a step whose work does not stand).** Task `w` implements nothing and
waits for its attestation at its test, its input `a` done, while its row there is not completed and holds no approval.
The close changes nothing: the settle's loop skips `w` (`Step.lean:470-473`), and `returnLacking` reads only passed
tasks and merges at their gate. `w`'s read is not due (no run stands at its place). Read from the code: no fact reaches
it. The copy waits a task for its attestation only after a report at that place completed its row: `returnAttested`
from a failing report, `passAttested`'s gate from `moveOn` after a report or after a pull request event that reads the
implementer's written row; `report` writes `completed` as the event's time, no write resets a row (the GitHub write
changes decisions alone, a re-admission keeps the rows), and a task that enters the place again runs there before it
waits. A report at time 0 writes `completed` 0; no engine event has that time. -/
theorem cx_workNotStanding :
    Inv workUnstood ∧ Inv (closeFact step workUnstood 300 []) ∧ CloseOK step 300 [] workUnstood ∧
      WorkNotStanding (closeFact step workUnstood 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step workUnstood 300 []) := by
  have hc : closeFact step workUnstood 300 [] = workUnstood := by decide +kernel
  rw [hc]
  refine ⟨by inv_dec unstoodRank, by inv_dec unstoodRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨unstoodWait, by decide +kernel, by decide +kernel⟩, ?_⟩
  exact not_progressing_of (t := unstoodWait) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## The close's part is false over the copy -/

/-- **`CloseProgress step` is false**: the pull request that moved after the pass (`cx_pullMovedAfterPass`), at the
close with no engine acts (`mid = []`). -/
theorem closeProgress_false : ¬ CloseProgress step := by
  intro h
  obtain ⟨h0, h1, hC, -, hP⟩ := cx_pullMovedAfterPass
  exact hP (h (fun _ => True) pullMoved 300 [] h0 h1 hC (fun _ _ _ => trivial))

/-! ## The axioms check -/

/-- info: 'Workflow.Progress.Close.Cx.no_move_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_move_all
/-- info: 'Workflow.Progress.Close.Cx.idle_merge_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms idle_merge_no_move
/-- info: 'Workflow.Progress.Close.Cx.cx_mergeAtClosedPull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mergeAtClosedPull
/-- info: 'Workflow.Progress.Close.Cx.fact_mergeAtClosedPull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_mergeAtClosedPull
/-- info: 'Workflow.Progress.Close.Cx.factKeepsProgress_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factKeepsProgress_false
/-- info: 'Workflow.Progress.Close.Cx.cx_pullMovedAfterPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_pullMovedAfterPass
/-- info: 'Workflow.Progress.Close.Cx.fact_pullMovedAfterPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_pullMovedAfterPass
/-- info: 'Workflow.Progress.Close.Cx.cx_finishedAttesterOnMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_finishedAttesterOnMain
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
/-- info: 'Workflow.Progress.Close.Cx.cx_approvalNotAtHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_approvalNotAtHead
/-- info: 'Workflow.Progress.Close.Cx.approvalBehind_gateOpens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms approvalBehind_gateOpens
/-- info: 'Workflow.Progress.Close.Cx.fact_approvalNotAtHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_approvalNotAtHead
/-- info: 'Workflow.Progress.Close.Cx.cx_gateUnreadable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_gateUnreadable
/-- info: 'Workflow.Progress.Close.Cx.fact_gateUnreadable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_gateUnreadable
/-- info: 'Workflow.Progress.Close.Cx.cx_workNotStanding' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_workNotStanding
/-- info: 'Workflow.Progress.Close.Cx.closeProgress_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgress_false

end Cx
end Close
end Progress
end Workflow
