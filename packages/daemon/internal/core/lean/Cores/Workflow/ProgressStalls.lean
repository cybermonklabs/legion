import Cores.Workflow.ProgressStated
import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressWrites

/-!
# The SHARED stalls of #10082's core, each refuting progress by a fact (INFRA-6532)

Guarantee 1 is stated in full (`ProgressStated.lean`, `FactKeepsProgress`): no exclusion. Each case a SHARED stall makes
false on #10082's copy (main has the same stall; its fix lands after the cutover as its own pull request) is a `sorry`
in a branch of a case split on exactly that configuration (`ProgressClose.lean` names each), and its comment cites the
control here that reaches it. Each control is kernel-checked (`decide +kernel`, never `native_decide`) and rests on the
three standard axioms alone.

Each stall's control (`Stalls`) is a state `s` that keeps the invariant (`Inv`) and `Kept`, a fact from `s` whose acts
and close meet the fact's contract (`FactActs`), and an open task of the fact's result, in an issue that wants agents,
with no next move whatever notices reach. So each refutes `FactKeepsProgress step` (`Stalls.refutes`). Each theorem
also states that the stall's configuration (the predicate of `ProgressClose.lean`) holds of the result, and, where the
close's sorry is the one it reaches, that the result keeps the invariant and `Kept`, as the close's hypotheses do.

| Stall (the plan's stall list; the predicate of `ProgressClose.lean`) | Control |
| --- | --- |
| A task idle at its merge whose own pull request the record does not hold, report taken (`MergeAtClosedPull`) | `mergeAtClosedPull_stalls` |
| A finished attester, uncovered, every input passed, that no rerun or rejoin takes and no verifying holds: it implements, an input passed at no head, or its join is not ready (`FinishedAttesterUncovered`) | `ProgressCloseResidue.lean` |
| `PullMovedAfterPass` | `pullMoved_stalls` |
| `ApprovalNotAtHead` | `approvalNotAtHead_stalls` |
| A task that neither implements nor merges, `containsAttestationHeads` false (`TesterMissingAttestationHead`) | `attestHeadScope_stalls` |
| `MergeMissingAttestationHead` | `mergeMissingHead_stalls` |
| A wait for attestation whose work does not stand (`WorkNotStanding`) | `workNotStanding_stalls` |
| A pass at no head (`HeadsRecorded` false) | `headsUnrecorded_stalls` |
| A task idle at its review whose reviewer's report was taken (`ReviewRoundOpen`) | `reviewRound_stalls` |
| A carried running task idle at a step with nothing owed after a re-admission (`Writes.ReadmitStalls`), one that waited for its agent among them | `readmit_stalls`, `readmit_agent_stalls` |
| A tree-cleared member left at its step, its pull request deleted, no owe and no run | ProgressProof's `treeClear_route_breaks` (`infra-6532/progress-b`) |

The copy's settle rejoins an attester that implements nothing whose own evidence for an input is stale, passed or
waiting, on main or not, and reruns such a done attester first in each pass (`ownEvidenceStale`, `rerunsDone`,
`Step.lean`). Three controls read states the copy moves by those rules, each with the planted fault the rule removes:
`staleEvidence_stalls` (an attester waiting at its gate, not on main) and `mainGate_stalls` (the same on main), where
only the stale clause of the waiting rejoin holds (`SettleAttest.RejoinsWaiting`), and `finishedAttester_stalls` (a
done tester not on main), where the rerun's test holds and the pass without the rerun (`settlePass`) leaves the tester
done. In each the close rejoins the attester (M5), and the input that waits for its coverage moves through it (M6).

`settleFixpoint_onePass` is the fault the settle's repeated pass removes: one pass of it at a fact's close leaves a
task passed with its attestation complete, which the copy's settle makes done.
-/

namespace Workflow
namespace Progress
namespace Stalls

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
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

instance (s : State) : Decidable (PassReadHead s) := by unfold PassReadHead; infer_instance
instance (s : State) : Decidable (Kept s) :=
  decidable_of_iff (PassReadHead s ∧ VerifyingGuardIdle s ∧ VerifyingMerges s)
    ⟨fun h => ⟨h.1, h.2.1, h.2.2⟩, fun h => ⟨h.1, h.2, h.3⟩⟩

/-! ## Deciding the stall's configurations (`ProgressClose.lean`) -/

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (Close.NoMergeAtClosedPull s) := by unfold Close.NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (Close.ReviewRoundOpen s t) := by
  unfold Close.ReviewRoundOpen; infer_instance
instance (s : State) : Decidable (Close.NoReviewRoundOpen s) := by unfold Close.NoReviewRoundOpen; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.ApprovalNotAtHead s) := by unfold Close.ApprovalNotAtHead; infer_instance
instance (s : State) : Decidable (Close.TesterMissingAttestationHead s) := by
  unfold Close.TesterMissingAttestationHead; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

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

/-- The fact with no acts, its close with no engine acts (`mid = post = []`), meets its contract where its `Settle` and
its `AgentAvailable` each mint ids above 0. -/
theorem factActs_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    FactActs step tm [] [] s [] [] :=
  ⟨rfl, h1, rfl, h2, rfl, trivial⟩

/-! ## The control's shape -/

/-- **A control of a stall.** From `s`, which keeps the invariant and `Kept`, the fact `acts`, its close at `tm`
with the engine's acts `mid` and `post`, meets the fact's contract; its result is an issue that wants agents, and `t` is
an open task of it with no next move, whatever notices reach. -/
structure Stalls (s : State) (acts : List Act) (tm : Core.Time) (mid post : List Act) (t : Task) : Prop where
  inv : Inv s
  kept : Kept s
  facts : FactActs step tm mid post s [] acts
  wants : (factOf step s acts tm mid post).outOfWorkflow = false
  mem : t ∈ (factOf step s acts tm mid post).tasks
  unfinished : Finished t = false
  stuck : ∀ reaches, ¬ NextMove reaches (factOf step s acts tm mid post) t

/-- **Each control refutes guarantee 1 over a fact** (`FactKeepsProgress`, `ProgressStated.lean`), whatever notices
reach. -/
theorem Stalls.refutes {s : State} {acts : List Act} {tm : Core.Time} {mid post : List Act} {t : Task}
    (h : Stalls s acts tm mid post t) : ¬ FactKeepsProgress step := fun hp =>
  h.stuck (fun _ => True) ((hp (fun _ => True) s acts tm mid post (invL_of h.inv) h.kept (factActsL_of h.facts)
    (fun _ _ _ => trivial)).2.2 h.wants t ⟨h.mem, h.unfinished⟩)

/-- A control whose fact has no acts and whose close changes nothing: the state is its own result. -/
theorem stalls_static {s : State} {tm : Core.Time} {t : Task} (hc : factOf step s [] tm [] [] = s) (hI : Inv s)
    (hK : Kept s) (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2)
    (hw : s.outOfWorkflow = false) (hm : t ∈ s.tasks) (hf : Finished t = false)
    (hs : ∀ reaches, ¬ NextMove reaches s t) : Stalls s [] tm [] [] t :=
  ⟨hI, hK, factActs_nil h1 h2, by rw [hc]; exact hw, by rw [hc]; exact hm, hf, by rw [hc]; exact hs⟩

/-! ## Reading no next move -/

/-- No task of `s` has a next move where no task of `s` waits for nothing, for its agent or for a join, has its read due,
or is held by a verifying (waits for one, or verifies, while a task verifies): every case but M6 needs one of these of
its own task (`needsWait` and `startReady` need it unstarted, so idle), and M6 needs a next move of another task of
`s`. By induction on `NextMove`, so a cycle of waits (M6) has no next move. -/
theorem no_move_all {reaches : Notice → Prop} {s : State}
    (h : ∀ x ∈ s.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
      ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue s x) ∧
      ¬ ((x.wait = WaitVerifying ∨ x.state = TaskVerifying) ∧ ∃ u ∈ s.tasks, u.state = TaskVerifying)) :
    ∀ x, NextMove reaches s x → x ∉ s.tasks := by
  intro x hx
  induction hx with
  | owed hi _ => exact fun hm => (h _ hm).1 hi
  | held _ hs hw => exact fun hm => (h _ hm).2.1 ⟨hs, hw⟩
  | report hi _ => exact fun hm => (h _ hm).1 hi
  | read ha hr => exact fun hm => (h _ hm).2.2.2.1 ⟨ha, hr⟩
  | join hs hw => exact fun hm => (h _ hm).2.2.1 ⟨hs, hw⟩
  | waitsOn _ hw _ ih => exact fun _ => ih hw.mem
  | notice _ hn _ => exact fun hm => by cases hn <;> exact (h _ hm).1 ‹Idle _›
  | mergeQueued hq => exact fun hm => (h _ hm).1 hq.1
  | needsWait hu => exact fun hm => (h _ hm).1 hu.idle
  | startReady _ hu => exact fun hm => (h _ hm).1 hu.idle
  | heldByVerifying hw hv => exact fun hm => (h _ hm).2.2.2.2 ⟨hw, hv⟩

/-- A task idle at a step that is neither an acceptance, an implementation nor a merge, at a place above 0, has no next
move where no start is owed to it and its run's report is not owed: M7's notices need an acceptance, an implementation
or a merge, M8 a merge, and M6 for an unstarted task and M9 need it at place 0. -/
theorem idle_other_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hA : phaseAt t ≠ Accepting) (hP : phaseAt t ≠ Implementing) (hM : phaseAt t ≠ Merging)
    (h0 : t.«at» ≠ 0) : ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ hr => exact hR hr
  | read ha _ => rcases ha with ha | ha
                 · exact hnp ha
                 · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ => rcases ha with ha | ha
                      · exact hnp ha
                      · exact hna ha.2
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hA hp
    | pullRequestElsewhere _ hp _ => exact hP hp
    | mergedIntoIssueBase _ hp => exact hM hp
    | closeHeld _ hp => exact hM hp
    | pullRequestClosed _ hp => exact hM hp
  | mergeQueued hq => exact hM hq.2.1
  | needsWait hu => exact h0 hu.2.2
  | startReady _ hu => exact h0 hu.2.2
  | heldByVerifying hw' =>
    rcases hw' with hw' | hw'
    · rw [hw] at hw'; exact absurd hw' (by decide +kernel)
    · rw [hs] at hw'; exact absurd hw' (by decide +kernel)

/-- A task idle at its merge has no next move where no start is owed to it, its run's report is not owed, and its own
pull request is neither open, merged nor closed: M7's merge notices read its own pull request merged
(`mergedIntoIssueBase`, and `closeHeld` through `onMainByOwnPullRequest`) or closed, M8 open, and M6 for an unstarted
task and M9 need it at place 0, where no step, so no merge, stands. -/
theorem idle_merge_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hM : phaseAt t = Merging) (hOp : t.pullState ≠ PullRequestOpen)
    (hMg : t.pullState ≠ PullRequestMerged) (hCl : t.pullState ≠ PullRequestClosed) (h0 : t.«at» ≠ 0) :
    ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  have hom : onMainByOwnPullRequest t = false := by
    unfold onMainByOwnPullRequest; simp [hMg]
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ hr => exact hR hr
  | read ha _ => rcases ha with ha | ha
                 · exact hnp ha
                 · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ => rcases ha with ha | ha
                      · exact hnp ha
                      · exact hna ha.2
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact absurd (hM.symm.trans hp) (by decide +kernel)
    | pullRequestElsewhere _ hp _ => exact absurd (hM.symm.trans hp) (by decide +kernel)
    | mergedIntoIssueBase _ _ hm => exact hMg hm
    | closeHeld _ _ hm => rw [hom] at hm; exact absurd hm (by decide)
    | pullRequestClosed _ _ hc => exact hCl hc
  | mergeQueued hq => exact hOp hq.2.2
  | needsWait hu => exact h0 hu.2.2
  | startReady _ hu => exact h0 hu.2.2
  | heldByVerifying hw' =>
    rcases hw' with hw' | hw'
    · rw [hw] at hw'; exact absurd hw' (by decide +kernel)
    · rw [hs] at hw'; exact absurd hw' (by decide +kernel)

/-- A task that is neither idle, waiting for its agent nor for a join, whose read is not due, that waits for no other
task (the decidable `WaitsForCases` false of every task) and that no verifying holds, has no next move
(`not_nextMove`, `Progress.lean`), whatever notices reach. The last premise `hV` excludes the case `heldByVerifying`
(the task waits for a verifying, or verifies, while a task of `s` verifies); where it is not given, `decide +kernel`
decides it on the concrete state. -/
theorem stuck_of {s : State} {t : Task} (hI : ¬ Idle t) (hA : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent))
    (hJ : ¬ (t.state = TaskRunning ∧ t.wait = WaitJoin)) (hR : ¬ (Attesting t ∧ ReadDue s t))
    (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u)
    (hV : ¬ ((t.wait = WaitVerifying ∨ t.state = TaskVerifying) ∧ ∃ u ∈ s.tasks, u.state = TaskVerifying) :=
      by decide +kernel) :
    ∀ reaches, ¬ NextMove reaches s t :=
  fun _ => not_nextMove hI hA hJ hR hW hV

/-! ## Reading a next move through a rejoined attester -/

/-- A state of two tasks progresses where its second task, an attester, waits for its join (M5) and its first passed
and waits for that attester (M6): the attester reads the first task's id, does not cover it, and is open. -/
theorem rejoined_progressing {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default]) (hm : s.tasks.getD 1 default ∈ s.tasks)
    (hs : (s.tasks.getD 1 default).state = TaskRunning) (hw : (s.tasks.getD 1 default).wait = WaitJoin)
    (hp : (s.tasks.getD 0 default).state = TaskPassed)
    (hne : (s.tasks.getD 1 default).id ≠ (s.tasks.getD 0 default).id)
    (ha : (s.tasks.getD 1 default).line.any (fun step => step.attests) = true)
    (hi : (s.tasks.getD 0 default).id ∈ attesterInputs s (s.tasks.getD 1 default))
    (hc : attesterCovered s (s.tasks.getD 1 default) = false) (hf : Finished (s.tasks.getD 1 default) = false) :
    Progressing reaches s := by
  have hb : NextMove reaches s (s.tasks.getD 1 default) := NextMove.join hs hw
  intro _ x ⟨hx, _⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · exact NextMove.waitsOn (Or.inl hp) (WaitsFor.attester hm hne ha AttestReach.self hi hc hf) hb
  · exact hb

/-! ## The steps -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", attests := true }

def reviewPlain : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- A run of the generation's runs: task `id` ran `entry` of `role` under `claim` at `place`. -/
def ran (id role claim : String) (place entry : Int64) : Run :=
  { (default : Run) with task := id, place := place, role := role, claim := claim, entry := entry, given := true }

/-! ## The merge at rest on no pull request of its own (the `classification-2026-12-18` row "Merger report with no
pull request", SHARED, after the cutover: `infra-6532/merger-no-pull-refused` 1921529e,
`infra-6532/merge-closed-pull` 990193e6) -/

/-- Task `m` of an issue in generation 3 stands idle at its merge, the only step of its line, and has no pull request
of its own (`pullState` empty); the run of its merger is open at place 1 in the generation. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- Before the merger reports: its row is not written, so its report is owed (M3). -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp" },
    runs := [{ ran "m" Merger "m" 1 1 with phase := Merging }], openRuns := [mergerOpenRun] }

/-- The merger's completion of `m`'s merge, entry 1 of generation 3, at the issue's head. -/
def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", record := "rec", version := 1, session := "s" }

/-- The fact: the merger's report at 200, then the close at 300 with no engine acts. -/
def mergeFact : List Act := [.event (NewReport 200 mergerReport)]

/-- The fact's result. -/
def mergeAtRest : State := factOf step mergeOwed mergeFact 300 [] []

/-- **Stall: a task idle at its merge whose own pull request the record does not hold, its report taken**
(`MergeAtClosedPull` on the task's own pull request; the classification's row "Merger report with no pull request",
ClassifyB's test `TestAMergerReportWithNoPullRequestLeavesTheMergeTaskANextMove` at
`origin/infra-6532/classify-merge-closed-pull` e7e63fbe; p-after-cutover's "merger report with no pull request
refused"). From `mergeOwed`, where `m`'s report is owed (M3), the merger's report meets the fact's contract; `report`
takes it (the row completed at 200) and moves nothing: #10082's `report` has no branch for a merge
(`Step.lean:601-766`). The close keeps the run (its task stands idle at its place) and moves nothing. No case of
`NextMove` reads the configuration: the report is taken (M3 needs it owed), M8 needs `m`'s own pull request open, M7's
merge notices need it merged or closed. -/
theorem mergeAtClosedPull_stalls :
    Stalls mergeOwed mergeFact 300 [] [] mergeTask ∧ NextMove (fun _ => True) mergeOwed mergeTask ∧
      Inv mergeAtRest ∧ Kept mergeAtRest ∧ Close.MergeAtClosedPull mergeAtRest mergeTask ∧
      ¬ Close.NoMergeAtClosedPull mergeAtRest := by
  refine ⟨⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    NextMove.report (by decide +kernel) (by decide +kernel), by unfold mergeAtRest; inv_dec (fun _ => 0),
    by decide +kernel, by decide +kernel, by decide +kernel⟩
  simp only [mergeFact, FactActs, ActsOK, CloseOK]
  decide +kernel

/-! ## An attester not on main whose own evidence went stale (row: Stale-evidence rerun) -/

/-- Task `t` implements and passed again at `h1`, the read of its own head `h1` standing (it compared no input: `t`
needs nothing); its run at place 1 stands. -/
def gateInput : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:t", head := "h1" }], readComparedKnown := true }

/-- The merge task `m` needs `t`; it waits at its merge's gate at its review, place 1, joined at `hm` (its own head
`hm`, and `t` at `h1`). -/
def gateMerge : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["t"], joinedHead := "hm", joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := "h1" }],
    pullHead := "hm" }

/-- `m`'s review completed and approved at its pull request's head `hm`, its evidence attesting `t` at `h0`, older than
`t`'s passed head `h1`. -/
def gateDeadlock : State :=
  { (default : State) with
    attests := true, owner := "L-1/architect", tasks := [gateInput, gateMerge], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1, ran "m" Reviewer "r" 1 2],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "hm",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "hm" } }],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h0", readHead := "hm", verdict := VerdictPass }] }

/-- `m` needs `t`. -/
def gateRank (x : String) : Nat := if x = "m" then 1 else 0

/-- **Control: the copy rejoins an attester that implements nothing, not on main, whose own evidence for an input is
stale** (the classification's row "Stale-evidence rerun, its two guards, rules 16 and 20"; after-cutover PR: stale
evidence, `infra-6532/stale-evidence`). `m` implements nothing, is not on main, waits at its gate at its review, and its
own evidence for `t` attests `t` at `h0`, not at `t`'s passed head `h1`. Its join is current, and its row neither failed,
requested changes nor holds only a completion a rejoin kept, so of the settle's waiting rejoin
(`SettleAttest.RejoinsWaiting`) only the stale clause (`ownEvidenceStale`) takes it: the close of the fact with no acts
rejoins `m`, running at its first attesting place and waiting for its join (M5), and `t`, whose finish waits for `m`'s
coverage, waits for `m` (M6). The planted fault is the waiting rejoin without the stale clause: it holds of no task
here, and each of `t` and `m` waits for the other (`ProgressCloseCx.gate_cycle`, `gate_no_moves`). -/
theorem staleEvidence_stalls :
    Inv gateDeadlock ∧ Kept gateDeadlock ∧ FactActs step 300 [] [] gateDeadlock [] [] ∧
      ((factOf step gateDeadlock [] 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((factOf step gateDeadlock [] 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ((factOf step gateDeadlock [] 300 [] []).tasks.getD 1 default).«at» = firstAttesting gateMerge ∧
      (∀ reaches, Progressing reaches (factOf step gateDeadlock [] 300 [] [])) ∧ onMain gateMerge = false ∧
      ownEvidenceStale gateDeadlock gateMerge = true ∧ joinedCurrent gateDeadlock.tasks gateMerge = true ∧
      ¬ SettleAttest.WorkRejected gateDeadlock gateMerge ∧ ¬ SettleAttest.WorkUnreported gateDeadlock gateMerge ∧
      SettleAttest.RejoinsWaiting gateDeadlock gateMerge :=
  ⟨by inv_dec gateRank, by decide +kernel, factActs_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel,
    fun _ => rejoined_progressing (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## A finished attester that does not cover its input (row: Stale-evidence rerun, its done-attester rerun) -/

/-- Task `a` implements and passed again at `h1`, the read of its own head standing; its run stands. -/
def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

/-- Task `b`, `a`'s tester, is done, its work not on main; it joined `a` at `h0`. -/
def doneTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }] }

/-- `b`'s evidence attests `a` at `h0`. -/
def testerDone : State :=
  { (default : State) with
    attests := true, tasks := [inputAgain, doneTester], runningAgentsKnown := true,
    runs := [ran "a" Implementer "i" 1 1],
    evidence := [{ (default : Attestation) with
      task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- `b` needs `a`. -/
def testerRank (x : String) : Nat := if x = "b" then 1 else 0

/-- **Control: the copy reruns a done attester whose own evidence is stale** (`rerunsDone`; the classification's row
"Stale-evidence rerun"; after-cutover PR: stale evidence, its done-attester rerun incl. on main, `infra-6532/reach-rules`
383d1656). Task `a` passed again at `h1`; its tester `b` is done, not on main, implements nothing, its join ready, and
attests `a` at `h0`. The rerun's test holds of `b`, so the first pass of the close's settle rejoins it before it reads
anything else: `b` runs at its first attesting place and waits for its join (M5), and `a`, whose finish waits for `b`'s
coverage, waits for `b` (M6). The planted fault is the pass without the rerun (`settlePass`): it leaves `b` done, an
attester that does not cover `a` and that no case of `NextMove` reads (`WaitsFor.attester` needs the attester open,
`WaitsFor.throughFinished` an input of it that has not passed). `ProgressCloseCx.cx_finishedAttesterOnMain` is the same
on main. -/
theorem finishedAttester_stalls :
    Inv testerDone ∧ Kept testerDone ∧ FactActs step 300 [] [] testerDone [] [] ∧
      ((factOf step testerDone [] 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((factOf step testerDone [] 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ((factOf step testerDone [] 300 [] []).tasks.getD 1 default).«at» = firstAttesting doneTester ∧
      (∀ reaches, Progressing reaches (factOf step testerDone [] 300 [] [])) ∧ onMain doneTester = false ∧
      rerunsDone testerDone doneTester = true ∧
      ((settlePass { s := testerDone, effects := [], «at» := 300 }).s.tasks.getD 1 default).state = TaskDone :=
  ⟨by inv_dec testerRank, by decide +kernel, factActs_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel,
    fun _ => rejoined_progressing (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## A pull request that moved after the pass (row: Pull request moved after the pass) -/

/-- Task `a` implements, passed at `h1`, joined at `h1`, and the read of its own head `h1` stands; its own pull request
is open at `h2`; its run stands. -/
def movedTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], pullState := PullRequestOpen, pullHead := "h2",
    readComparedKnown := true }

def pullMoved : State :=
  { (default : State) with
    attests := true, tasks := [movedTask], runs := [ran "a" Implementer "i" 1 1], runningAgentsKnown := true }

/-- **Stall: `PullMovedAfterPass`** (the classification's row "Pull request moved after the pass; review approved
behind the head"; after-cutover PR: pull moved after its pass and the approval re-entry,
`infra-6532/pull-moved-after-pass`). Task `a` passed at `h1` and the read of its own head stands, while its own pull
request is open at `h2` (a push after the pass, which the engine's GitHub write records). The close changes nothing:
`finishAttested` needs its pull request at its joined head (`passedHeadCurrent`), and #10082's `returnLacking` returns
only a read that lacks an input or a head no read can serve (`returnsLacking`, `Step.lean:961-964`). Its read stands,
so none is due, and it waits for no task. With the rule (`ProgressCloseCx.pullMoved_control` on b66fed97) the settle
returns `a` to its implementation (M1). -/
theorem pullMoved_stalls :
    Stalls pullMoved [] 300 [] [] movedTask ∧ factOf step pullMoved [] 300 [] [] = pullMoved ∧ Kept pullMoved ∧
      Close.PullMovedAfterPass pullMoved := by
  have hc : factOf step pullMoved [] 300 [] [] = pullMoved := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec (fun _ => 0)) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel, ⟨movedTask, by decide +kernel⟩⟩

/-! ## An approval behind the head (row: Pull request moved after the pass; review approved behind the head) -/

/-- Task `d` implements and is done. -/
def doneInput : Task :=
  { (default : Task) with id := "d", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hd", joinedHead := "hd" }

/-- The merge task `m` needs `d`; it waits at its merge's gate at its review, place 1, joined at `h1` (its own head's
read stands for `d` at `hd`); its own pull request has no recorded state and stands at `h2`. -/
def approvedMerge : Task :=
  { (default : Task) with
    id := "m", line := [reviewPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["d"], joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }],
    pullHead := "h2", readCompared := [{ key := "d", head := "hd" }], readComparedKnown := true }

/-- `m`'s review row is completed and approved at `h1`; the run of its review stands. -/
def approvalBehind : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, approvedMerge], runs := [ran "m" Reviewer "r" 1 1], runningAgentsKnown := true,
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "h1",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1" } }] }

/-- `m` needs `d`. -/
def approvedRank (x : String) : Nat := if x = "m" then 1 else 0

/-- **Stall: `ApprovalNotAtHead`** (the classification's row "Pull request moved after the pass; review approved
behind the head"; after-cutover PR: pull moved after its pass and the approval re-entry,
`infra-6532/pull-moved-after-pass`). The merge task `m` waits at its gate at its review, its row approved at `h1`
while its own pull request stands at `h2`. The close changes nothing: #10082's settle holds a review whose approval is
not at the pull request's head (`Step.lean:500-502`) and enters it nowhere again. `d` is done, `m`'s read stands, so
none is due, and `m` waits for no task. With the rule (`ProgressCloseCx.approvalBehind_control` on b66fed97) the settle
enters the review again (M1). -/
theorem approvalNotAtHead_stalls :
    Stalls approvalBehind [] 300 [] [] approvedMerge ∧ factOf step approvalBehind [] 300 [] [] = approvalBehind ∧
      Kept approvalBehind ∧ Close.ApprovalNotAtHead approvalBehind := by
  have hc : factOf step approvalBehind [] 300 [] [] = approvalBehind := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec approvedRank) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel, by decide +kernel⟩

/-! ## The attestation-head fence of a tester (row: Attestation-head scope) and of the merge task -/

/-- `w` implements and is done at `hw`. -/
def wDone : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }] }

/-- `v` tests `w`, does not read `t`, and is done. -/
def vDone : Task := { (default : Task) with
  id := "v", line := [testStep], «at» := 1, state := TaskDone, needs := ["w"], passedHead := "hv", joinedHead := "hv",
  joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }] }

/-- `t` tests `w`, implements nothing, does not merge, and passed; the read of its own head stands, having compared
`w` at `hw` and `v`'s attestation of `w` at `r`, and its join holds no `attestation:w:v:1`. -/
def tD : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["w"], passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "w", head := "hw" }],
  readCompared := [{ key := "attestation:w:v:1", head := "r" }, { key := "w", head := "hw" }],
  readComparedKnown := true }

/-- `t` and `v` each attested `w` at `hw` passing; `v` read at `r`. -/
def siblingEvidence : List Attestation :=
  [{ (default : Attestation) with
      task := "w", attester := "t", position := 1, entry := 1, sourceHead := "hw", readHead := "rt",
      verdict := VerdictPass },
   { (default : Attestation) with
      task := "w", attester := "v", position := 1, entry := 2, sourceHead := "hw", readHead := "r",
      verdict := VerdictPass }]

def sD : State :=
  { (default : State) with
    attests := true, tasks := [wDone, vDone, tD], runningAgentsKnown := true, evidence := siblingEvidence }

/-- The rank of the needs `v → w`, `t → w`. -/
def rankD (x : String) : Nat := if x = "w" then 0 else 1

/-- **Stall: a task that neither implements nor merges, whose read lacks an attestation head**
(`containsAttestationHeads` false; the classification's row "Attestation-head scope"; after-cutover PR:
attestation-head scope, `infra-6532/attest-head-scope`). The tester `t` implements nothing, does not merge, and passed;
its read stands and its join holds no `attestation:w:v:1`, the head `v`, which does not read `t`, read `w` at. #10082's
finish reads that fence of every task (`finishPass`, `Attest.lean:857-858`), so `t` is never made done; `returnLacking`
returns only a task that implements (`readLacksInput`), and rejoins one only where no read can serve it. `w` and `v`
are done and nothing attests `t`, so it waits for no task, and its read stands. With the fence's scope
(`Witnesses/SiblingTesters.sD_finishes` on b66fed97) the close makes `t` done. -/
theorem attestHeadScope_stalls :
    Stalls sD [] 5 [] [] tD ∧ factOf step sD [] 5 [] [] = sD ∧ Kept sD ∧ Close.TesterMissingAttestationHead sD := by
  have hc : factOf step sD [] 5 [] [] = sD := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec rankD) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel, by decide +kernel⟩

/-- `t` is the merge task, the plan's one sink: it tests `w`, then merges, implements nothing, needs `w` and `v`, and
passed; the read of its own head stands, having compared `v` at `hv`, `w` at `hw` and `v`'s attestation of `w` at
`r`, and its join holds no `attestation:w:v:1`. -/
def tM : Task := { (default : Task) with
  id := "t", line := [testStep, mergeStep], «at» := 2, state := TaskPassed, needs := ["w", "v"], passedHead := "h",
  joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }],
  readCompared := [{ key := "attestation:w:v:1", head := "r" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }],
  readComparedKnown := true }

def sM : State :=
  { (default : State) with
    attests := true, tasks := [wDone, vDone, tM], runningAgentsKnown := true, evidence := siblingEvidence }

/-- The rank of the needs `v → w`, `t → w`, `t → v`. -/
def rankM (x : String) : Nat := if x = "w" then 0 else if x = "v" then 1 else 2

/-- **Stall: `MergeMissingAttestationHead`** (p-after-cutover's item decided 2026-12-18 19:41Z: "merge task whose read
lacks an attestation head rejoins"). The merge task `t` implements nothing and passed; its read stands, having
compared `v`'s attestation of `w` at `r`, which the read's answer did not hold (the outbox writes an `attestation:` key
only where the head holds that commit, `daemon/outbox_task_attestations.go:85-103`), so its join lacks it. The finish
waits for the fence (`containsAttestationHeads`); `returnLacking` returns only a task that implements, and rejoins
one only where no read can serve it; the settle rejoins a passed task only where its join is stale. `w` and `v` are
done, so `t` waits for no task, and its read stands. -/
theorem mergeMissingHead_stalls :
    Stalls sM [] 5 [] [] tM ∧ factOf step sM [] 5 [] [] = sM ∧ Kept sM ∧ Close.MergeMissingAttestationHead sM := by
  have hc : factOf step sM [] 5 [] [] = sM := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec rankM) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel, by decide +kernel⟩

/-! ## A wait whose work does not stand (row: Review handler, the unstood rejoin) -/

/-- Task `a` implements and is done at `h1`. -/
def doneImpl : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h1", joinedHead := "h1" }

/-- Task `w` implements nothing; it needs `a` and waits for its attestation at its test, place 1, whose row is not
written. -/
def unstoodWait : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"] }

def workUnstood : State :=
  { (default : State) with attests := true, tasks := [doneImpl, unstoodWait], runningAgentsKnown := true }

/-- `w` needs `a`. -/
def unstoodRank (x : String) : Nat := if x = "w" then 1 else 0

/-- **Stall: a wait for attestation whose work does not stand** (`WorkNotStanding`, its non-implementing, off-main
part; the classification's row "Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1)";
after-cutover PR: the review handler as an engine write, `infra-6532/review-handler`). Task `w` implements nothing, is
not on main, and waits for its attestation at its test, its input `a` done, while its row there is not completed and
holds no approval (the engine's review handler writes a decision on a row no report completed). The close changes
nothing: #10082's settle skips a wait whose work does not stand (`Step.lean:493-494`). No run of `w` stands, so no
read is due, and it waits for no task. With the unstood rejoin (`ProgressCloseCx.workUnstood_control` on b66fed97) the
settle rejoins it (M5). -/
theorem workNotStanding_stalls :
    Stalls workUnstood [] 300 [] [] unstoodWait ∧ factOf step workUnstood [] 300 [] [] = workUnstood ∧
      Kept workUnstood ∧ Close.WorkNotStanding workUnstood ∧ implements unstoodWait = false ∧
      onMain unstoodWait = false := by
  have hc : factOf step workUnstood [] 300 [] [] = workUnstood := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec unstoodRank) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## A pass at no head (row: Review handler, HANDOFF_HEAD_REQUIRED) -/

/-- `u` implements and is done. Its implementation step passed at no commit and with no pull request, so its passed
head is empty. Its review step, which attests nothing, set its joined head. -/
def uE : Task := { (default : Task) with
  id := "u", line := [implStep, reviewPlain], «at» := 2, state := TaskDone, passedHead := "", joinedHead := "hr",
  joinedInputs := [{ key := "head:u", head := "hr" }] }

/-- `t` implements, needs `u`, and passed. -/
def tE : Task := { (default : Task) with
  id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["u"], passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }] }

def sE : State := { (default : State) with attests := true, tasks := [uE, tE], runningAgentsKnown := true }

/-- `t` needs `u`. -/
def rankE (x : String) : Nat := if x = "t" then 1 else 0

/-- **Stall: a pass at no head** (`HeadsRecorded` false; the classification's row "Review handler:
HANDOFF_HEAD_REQUIRED"; after-cutover PR: the review handler as an engine write, `infra-6532/review-handler`). `u` is
done with an empty passed head: its implementation passed at no commit and with no pull request. So `t`'s join is
never ready (`joinInputs`): its finish waits for a current join, no read of its head is asked, and `returnLacking`
returns it only where its join is ready. The close changes no task. `u` is done, so `t` waits for no task (M6 needs
`u` open), and no run of `t` stands, so no read is due. -/
theorem headsUnrecorded_stalls :
    Stalls sE [] 5 [] [] tE ∧ factOf step sE [] 5 [] [] = sE ∧ Kept sE ∧ ¬ Close.HeadsRecorded sE := by
  have hc : factOf step sE [] 5 [] [] = sE := by decide +kernel
  exact ⟨stalls_static hc (by inv_dec rankE) (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel) (fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)),
    hc, by decide +kernel,
    fun h => h tE (by decide +kernel) uE (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel)⟩

/-! ## A task on main at its merge's gate, its own evidence stale (row: mainGate stall) -/

/-- The merge task `m` of `gateDeadlock`, its own pull request merged to main. -/
def mainMerge : Task := { gateMerge with pullState := PullRequestMerged }

/-- `gateDeadlock` with `m` on main: `m` waits at its gate, its join reading `t` at `h1`, its evidence attesting `t` at
`h0`. -/
def mainGate : State := { gateDeadlock with tasks := [gateInput, mainMerge] }

/-- **Control: the copy rejoins a task on main waiting at its merge's gate whose own evidence for an input is stale**
(the classification's row "mainGate stall and the close over an unmerged head"; after-cutover PR: mainGate's workflow
half, `infra-6532/main-gate`). As `gateDeadlock`, with `m`'s own pull request merged to main. The copy's gate
(`mergeAttested`) waits for every other task first, so `m`'s gate waits for `t`, and `t`'s finish waits for `m`,
which does not cover it at `h1`. The settle's waiting rejoin takes a task on main as well, and of it only the stale
clause (`ownEvidenceStale`) holds of `m`: the close rejoins `m`, running at its first attesting place and waiting for
its join (M5), and `t` waits for `m` (M6). The planted fault is the waiting rejoin without the stale clause: `m`'s join
is current and its row neither failed, requested changes nor holds only a completion a rejoin kept, so it would leave
`m` at its gate and each of `t` and `m` waiting for the other. -/
theorem mainGate_stalls :
    Inv mainGate ∧ Kept mainGate ∧ FactActs step 300 [] [] mainGate [] [] ∧
      ((factOf step mainGate [] 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((factOf step mainGate [] 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ((factOf step mainGate [] 300 [] []).tasks.getD 1 default).«at» = firstAttesting mainMerge ∧
      (∀ reaches, Progressing reaches (factOf step mainGate [] 300 [] [])) ∧ onMain mainMerge = true ∧
      ownEvidenceStale mainGate mainMerge = true ∧ joinedCurrent mainGate.tasks mainMerge = true ∧
      ¬ SettleAttest.WorkRejected mainGate mainMerge ∧ ¬ SettleAttest.WorkUnreported mainGate mainMerge ∧
      SettleAttest.RejoinsWaiting mainGate mainMerge :=
  ⟨by inv_dec gateRank, by decide +kernel, factActs_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel,
    fun _ => rejoined_progressing (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## A review whose report was taken (row: Review round) -/

/-- Task `r` implements at place 1 and reviews at place 2, where it stands idle; its pull request is open at `h1`. -/
def roundTask : Task := { (default : Task) with
  id := "r", line := [implStep, reviewPlain], «at» := 2, state := TaskRunning, passedHead := "h1", joinedHead := "h1",
  pullState := PullRequestOpen, pullHead := "h1" }

/-- The run of `r`'s review is open at place 2 in generation 1; its row is not written, so its report is owed (M3). -/
def roundOwed : State := { (default : State) with
  generation := 1, owner := "L-1/architect", tasks := [roundTask], runningAgentsKnown := true, lastEffect := 2,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
  runs := [ran "r" Implementer "i" 1 1, ran "r" Reviewer "r" 2 2],
  openRuns := [{ (default : OpenRun) with
                 generation := 1, task := "r", place := 2, role := Reviewer, claim := "r", entry := 2 }] }

/-- The reviewer's completion of entry 2 at `h1`, deciding nothing. -/
def reviewerReport : Report :=
  { (default : Report) with
    key := "rev-1", claim := "r", role := Reviewer, task := "r", generation := 1, serving := 1, entry := 2,
    commit := "h1", record := "rec", version := 1, session := "s", summary := "ok", body := "{}" }

/-- The fact: the reviewer's report at 200, then the close at 300 with no engine acts. -/
def roundFact : List Act := [.event (NewReport 200 reviewerReport)]

/-- The fact's result. -/
def roundOpen : State := factOf step roundOwed roundFact 300 [] []

/-- **Stall: a task idle at its review whose reviewer's report was taken, the round open** (the classification's row
"Review round"; after-cutover PR: the round's runner effect, `infra-6532/s3-round`). From `roundOwed`, where `r`'s
report is owed (M3), the reviewer's report meets the fact's contract; `report` takes it, the row completed at 200, and
the review round, which no decision settles, opens (`settleRound`'s last exit, `openRound`): `r` stays idle at its
review. #10082's runner drops the round effect (`corerun/workflowcore/round_effect_test.go`; `core/daemon/workflow.go`
passes it to no table), so no round notice reaches anyone, and `NoticeOwed` has no case for it. No case of `NextMove`
reads the configuration: the report is taken (M3 needs it owed), no start is owed, and M7 and M8 read an acceptance,
an implementation or a merge. -/
theorem reviewRound_stalls :
    Stalls roundOwed roundFact 300 [] [] (roundOpen.tasks.getD 0 default) ∧
      NextMove (fun _ => True) roundOwed roundTask ∧ Inv roundOpen ∧ Kept roundOpen ∧
      Close.ReviewRoundOpen roundOpen (roundOpen.tasks.getD 0 default) ∧ ¬ Close.NoReviewRoundOpen roundOpen := by
  refine ⟨⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    NextMove.report (by decide +kernel) (by decide +kernel), by unfold roundOpen; inv_dec (fun _ => 0),
    by decide +kernel, by decide +kernel, by decide +kernel⟩
  simp only [roundFact, FactActs, ActsOK, CloseOK]
  decide +kernel

/-! ## The settle's one pass -/

/-- `w` at its implementation step, its run open, its own pull request merged to main. -/
def w0 : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskRunning,
  passedHead := "hw", joinedHead := "hw", joinedInputs := [{ key := "head:w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := "hw" }

/-- `u` tests `w`, waits for its attestation, its own pull request merged at `hu`. -/
def u0 : Task := { (default : Task) with
  id := "u", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["w"],
  passedHead := "hu", joinedHead := "hu", joinedInputs := [{ key := "w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := "hu" }

/-- `t` implements and passed, its join current at `u`'s and `w`'s passed heads and holding the head `u`'s pass of `w`
read, and the read of its own head stands, having compared them. -/
def tA : Task := { (default : Task) with
  id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "attestation:w:u:1", head := "ru" }, { key := "head:t", head := "h" },
    { key := "u", head := "hu" }, { key := "w", head := "hw" }],
  readCompared := [{ key := "attestation:w:u:1", head := "ru" }, { key := "u", head := "hu" },
    { key := "w", head := "hw" }], readComparedKnown := true }

/-- Before the fact: `w`'s implementer completed at `hw` (its row), `u`'s tester passed `w` at `hw` (its row and its
evidence), `w`'s run open; the issue's pull request is open at `hw`. The state is `Witnesses/SettleAgain.lean`'s
`preSpared` with `tAs`: the tester passes, so the waiting rejoin (`OnMainRejoin.rejoins_waiting_on_main`) spares it. -/
def settleOnce : State :=
  { (default : State) with
    attests := true, tasks := [w0, u0, tA],
    rows := [{ (default : Row) with
               task := "w", place := 1, role := Implementer, claim := "i", commit := "hw", completed := 2 },
             { (default : Row) with
               task := "u", place := 1, role := Tester, claim := "t", commit := "hu", verdict := VerdictPass,
               completed := 3 }],
    evidence := [{ (default : Attestation) with
      task := "w", attester := "u", position := 1, entry := 2, sourceHead := "hw", readHead := "ru",
      verdict := VerdictPass }],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" },
    runs := [ran "w" Implementer "i" 1 1, ran "u" Tester "t" 1 2], runningAgentsKnown := true,
    openRuns := [{ generation := 0, task := "w", place := 1, role := Implementer, claim := "i", entry := 1,
                   retroOpen := false }] }

/-- The issue's own pull request's event at `hw`, for `w`. -/
def passes : Event := NewPullRequest 4 {
  task := "w", own := true, tells := false,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" } }

def settleFact : List Act := [.event passes]

/-- The state the fact's close settles. -/
def beforeSettle : State := runActs step settleOnce settleFact

/-- One pass of the settle of the attestations over that state (`settlePass`). -/
def settledOnce : Stepping := settlePass { s := beforeSettle, effects := [], «at» := 5 }

/-- The fact's result. -/
def settleResult : State := factOf step settleOnce settleFact 5 [] []

/-- `u` needs `w`, `t` needs `u`. -/
def rankA (x : String) : Nat := if x = "w" then 0 else if x = "u" then 1 else 2

/-- **The one-pass fault of the close's settle.** The fact: the issue's own pull request's event moves `w` on (its
implementer's row at the pull request's head): `w` passed. One pass of the settle of the attestations (`settlePass`)
finishes before it moves: `t`'s finish waits for `u`, which then moves on (its tester's pass of `w` at `w`'s head) to
passed. So one pass leaves `t` passed with its attestation complete (`settledOnce`), and the next pass changes the
tasks. The copy's settle repeats its pass until a pass changes nothing, so it makes `t` done, and so does the fact's
close (`settleResult`). -/
theorem settleFixpoint_onePass :
    Inv settleOnce ∧ Kept settleOnce ∧ FactActs step 5 [] [] settleOnce [] settleFact ∧ Inv settleResult ∧
      Kept settleResult ∧ (settledOnce.s.tasks.getD 2 default).state = TaskPassed ∧
      SettleAttest.AttestationComplete settledOnce.s (settledOnce.s.tasks.getD 2 default) ∧
      (settlePass settledOnce).s.tasks ≠ settledOnce.s.tasks ∧
      ((settleAttestations { s := beforeSettle, effects := [], «at» := 5 }).s.tasks.getD 2 default).state = TaskDone ∧
      (settleResult.tasks.getD 2 default).state = TaskDone := by
  refine ⟨by inv_dec rankA, by decide +kernel, ?_, by unfold settleResult; inv_dec rankA, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  simp only [settleFact, FactActs, ActsOK, CloseOK]
  decide +kernel

/-! ## A re-admission that carries a running task (row: p-guarantee-reach PR-9) -/

def testPlain : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- Task `a` runs its test at place 1, idle; its tester's run is open in generation 3, its row not written. -/
def carriedTask : Task := { (default : Task) with id := "a", line := [testPlain], «at» := 1, state := TaskRunning }

/-- Generation 3: `a`'s tester's run of entry 1 open and standing; its report is owed (M3). -/
def beforeReadmit : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [carriedTask], runningAgentsKnown := true,
    runs := [ran "a" Tester "t" 1 1], entries := [{ role := Tester, entry := 1 }],
    openRuns := [{ (default : OpenRun) with
                   generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 1 }] }

/-- The re-admission into generation 4 (`Readmitted`): the task carried with its place and state, the runs of the old
generation not the new one's; the record's open run, of generation 3, stays for the engine to end. -/
def readmitted : State := { beforeReadmit with generation := 4, runs := [] }

def readmitFact : List Act := [.write readmitted]

/-- **Stall: a carried running task idle at a step with nothing owed after a re-admission** (`Writes.ReadmitStalls`,
`ProgressWrites.lean`; p-guarantee-reach PR-9, the re-admission as a workflow-core event). From `beforeReadmit`, where
`a`'s report is owed (M3), the fact's one act is the re-admission (`EngineWrite.readmit`), which on #10082 leaves no
start to the fact: a carried running task stays idle with nothing owed until admission's next promotion pass
(`admit/admit.go:3452-3591`), which the copy does not model. The write's result is in `ReadmitStalls`: `a` runs at its
step waiting for nothing and carries nothing in generation 4 (its run is of generation 3). The close ends nothing the
core owes and starts nothing: `a` has no start owed, no run of the generation (M3), and stands at a test, which no
notice reads. -/
theorem readmit_stalls :
    Stalls beforeReadmit readmitFact 300 [] [] carriedTask ∧ NextMove (fun _ => True) beforeReadmit carriedTask ∧
      Readmitted beforeReadmit readmitted ∧ Writes.ReadmitStalls readmitted := by
  have hre : Readmitted beforeReadmit readmitted := by dsimp only [Readmitted]; decide +kernel
  refine ⟨⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    NextMove.report (by decide +kernel) (by decide +kernel), hre,
    ⟨carriedTask, by decide +kernel, ⟨rfl, rfl⟩, by decide +kernel, by decide +kernel⟩⟩
  refine ⟨trivial, [], [], EngineWrite.readmit _ _ hre, by contract_dec (fun _ => 0), by decide +kernel,
    by decide +kernel, ?_⟩
  exact ⟨rfl, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- **The PR-9 split's control at a fact's first state** (`fact_keeps_progress_step`, `ProgressFinal.lean`): `readmitted`,
the state `readmit_stalls`' re-admission leaves, as the loader gives it after `CarryPlan`, meets the statement's
premises (`InvL`: the contract and the running steps; `Ledger []` is not read where the PR-9 state stands) and `Kept`,
the fact with no acts meets `FactActsL`, and it leaves `carriedTask` with no next move. -/
theorem readmit_start_stalls :
    InvL readmitted ∧ Kept readmitted ∧ FactActsL step 300 [] [] readmitted [] [] ∧ Writes.ReadmitStalls readmitted ∧
    ∀ reaches, ¬ Progressing reaches (factOf step readmitted [] 300 [] []) := by
  obtain ⟨hS, -, -, hR⟩ := readmit_stalls
  refine ⟨⟨contractL_of (by contract_dec (fun _ => 0)), fun _ => ⟨by decide +kernel, fun h => absurd hR h⟩⟩,
    kept_empty rfl (by decide +kernel), ⟨rfl, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩, hR,
    fun reaches hp => ?_⟩
  exact hS.stuck reaches (hp hS.wants carriedTask ⟨hS.mem, hS.unfinished⟩)

/-! ## A re-admission that ends a wait for an agent (row: p-guarantee-reach PR-9) -/

/-- Task `a` at its test, place 1, waiting for its tester's agent. -/
def waitingTask : Task := { carriedTask with wait := WaitAgent }

/-- The start of `a`'s test, as the engine hands it and as its held start keeps it. -/
def testStart : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 1, phase := Testing }

/-- The core's held start of `testStart` (episode 1) in generation 3. -/
def testHeld : AgentWaiter :=
  { generation := 3, task := "a", place := 1, role := Tester, claim := "t", agent := "", claimAgent := "t",
    since := 100, episode := 1, childrenHeld := false, start := testStart }

/-- Generation 3: `a` waits for its agent on `testHeld`, an agent no running step holds. -/
def beforeAgentReadmit : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [waitingTask], runningAgentsKnown := true,
    agentWaiters := [testHeld], lastEffect := 2 }

/-- The re-admission into generation 4 (`Readmitted`): `a` carried with its place and state, waiting for nothing
(`record/plan.go:1579-1583`); the held start the next load reads is the obligation of generation 3. -/
def agentReadmitted : State := { beforeAgentReadmit with generation := 4, tasks := [carriedTask] }

def agentReadmitFact : List Act := [.write agentReadmitted]

/-- **Stall: a re-admission ends a task's wait for its agent** (`Writes.ReadmitStalls`; p-guarantee-reach PR-9, the
re-admission as a workflow-core event). From `beforeAgentReadmit`, where `a` waits for its agent on the held start of its
generation, an agent no running step holds, so the close of a fact with no acts releases it (M1, the control), the
fact's one act is the re-admission (`EngineWrite.readmit`), which carries `a` waiting for nothing
(`record/plan.go:1579-1583`; Go's test `workflow/agent_wait_stale_mark_test.go:25`
`TestACarriedPlanKeepsNoWaitForAnAgent`) and leaves no start to the fact. The write's result is in `ReadmitStalls`: `a`
runs at its step waiting for nothing and carries nothing in generation 4. The close's `AgentAvailable` withdraws the
held start of generation 3 and starts nothing: `a` has no start owed, no run, and stands at a test, which no notice
reads. -/
theorem readmit_agent_stalls :
    Stalls beforeAgentReadmit agentReadmitFact 300 [] [] carriedTask ∧
      NextMove (fun _ => True) (factOf step beforeAgentReadmit [] 300 [] [])
        ((factOf step beforeAgentReadmit [] 300 [] []).tasks.getD 0 default) ∧
      Readmitted beforeAgentReadmit agentReadmitted ∧ Writes.ReadmitStalls agentReadmitted := by
  have hre : Readmitted beforeAgentReadmit agentReadmitted := by dsimp only [Readmitted]; decide +kernel
  refine ⟨⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩,
    NextMove.owed (by decide +kernel) (by decide +kernel), hre,
    ⟨carriedTask, by decide +kernel, ⟨rfl, rfl⟩, by decide +kernel, by decide +kernel⟩⟩
  refine ⟨trivial, [], [], EngineWrite.readmit _ _ hre, by contract_dec (fun _ => 0), by decide +kernel,
    by decide +kernel, ?_⟩
  exact ⟨rfl, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-! ## The control of `NoMergeWaits`: without it a re-admission breaks the ledger outside PR-9's configuration -/

def mergeOnly : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- The start of `a`'s merge, as a held start would keep it. -/
def mergeStart : Owe :=
  { (default : Owe) with claim := "m", role := Merger, task := "a", place := 1, phase := Merging }

/-- A held start of `a`'s merge (episode 1) in generation 3: a wait the core never makes (`NoMergeWaits`). -/
def mergeHeld : AgentWaiter :=
  { generation := 3, task := "a", place := 1, role := Merger, claim := "m", agent := "", claimAgent := "m",
    since := 100, episode := 1, childrenHeld := false, start := mergeStart }

/-- Task `a` waits for its agent at its merge, its own pull request merged to main, no link holding the close; its start
is owed at that place. -/
def mergeWaiting : Task :=
  { (default : Task) with
    id := "a", line := [mergeOnly], «at» := 1, state := TaskRunning, wait := WaitAgent,
    pullState := PullRequestMerged }

def beforeMergeReadmit : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeWaiting], runningAgentsKnown := true,
    agentWaiters := [mergeHeld], lastEffect := 2,
    owed := [{ effect := 1, claim := "m", task := "a", place := 1, role := Merger, entry := 0 }] }

def mergeReadmitted : State :=
  { beforeMergeReadmit with generation := 4, tasks := [{ mergeWaiting with wait := "" }] }

/-- **`NoMergeWaits` is what `ledger_readmit` reads of a task that waited for its agent** (the control of the contract
part, `Progress.lean`): `beforeMergeReadmit` meets every part of `Contract` but `NoMergeWaits` (its one held start is a
merge's), no hold, and every task's history; the re-admission into generation 4 leaves `a` idle at its merge with its
start owed, so outside PR-9's configuration (`ReadmitStalls` false), and its merge is not carried: its own pull request
merged to main and no link holds the close. So the ledger fails after the write, as `ledger_readmit` without
`NoMergeWaits` would have to deny. -/
theorem readmit_needs_noMergeWaits :
    ¬ NoMergeWaits beforeMergeReadmit ∧
      (Contract { beforeMergeReadmit with agentWaiters := [{ mergeHeld with start := testStart }] }) ∧
      NoHolds beforeMergeReadmit ∧ Ledger [] beforeMergeReadmit ∧ Readmitted beforeMergeReadmit mergeReadmitted ∧
      ¬ Writes.ReadmitStalls mergeReadmitted ∧ ¬ Ledger [] mergeReadmitted :=
  ⟨by decide +kernel, by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel,
    by dsimp only [Readmitted]; decide +kernel, by unfold Writes.ReadmitStalls; decide +kernel, by decide +kernel⟩

/-! ## The axioms check: every control rests on the three standard axioms alone -/

/-- info: 'Workflow.Progress.Stalls.Stalls.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Stalls.refutes
/--
info: 'Workflow.Progress.Stalls.mergeAtClosedPull_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergeAtClosedPull_stalls
/-- info: 'Workflow.Progress.Stalls.staleEvidence_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms staleEvidence_stalls
/--
info: 'Workflow.Progress.Stalls.finishedAttester_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finishedAttester_stalls
/-- info: 'Workflow.Progress.Stalls.pullMoved_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullMoved_stalls
/--
info: 'Workflow.Progress.Stalls.approvalNotAtHead_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms approvalNotAtHead_stalls
/--
info: 'Workflow.Progress.Stalls.attestHeadScope_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestHeadScope_stalls
/--
info: 'Workflow.Progress.Stalls.mergeMissingHead_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergeMissingHead_stalls
/--
info: 'Workflow.Progress.Stalls.workNotStanding_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workNotStanding_stalls
/--
info: 'Workflow.Progress.Stalls.headsUnrecorded_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms headsUnrecorded_stalls
/-- info: 'Workflow.Progress.Stalls.mainGate_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mainGate_stalls
/-- info: 'Workflow.Progress.Stalls.reviewRound_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewRound_stalls
/--
info: 'Workflow.Progress.Stalls.settleFixpoint_onePass' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleFixpoint_onePass
/-- info: 'Workflow.Progress.Stalls.readmit_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readmit_stalls
/--
info: 'Workflow.Progress.Stalls.readmit_start_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readmit_start_stalls
/--
info: 'Workflow.Progress.Stalls.readmit_agent_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readmit_agent_stalls
/--
info: 'Workflow.Progress.Stalls.readmit_needs_noMergeWaits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readmit_needs_noMergeWaits

end Stalls
end Progress
end Workflow
