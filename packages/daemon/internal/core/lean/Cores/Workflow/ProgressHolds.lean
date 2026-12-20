import Cores.Workflow.ProgressWrites
import Cores.Workflow.ProgressStated

/-!
# ProgressHolds: the held task, against progress (INFRA-6532)

The seven obsolete holds are gone from the copy (LEGION's decision of 2026-12-17 22:45Z; INFRA-3570 R29, R37, R41,
R42); `Faults/Hold*.lean` plants each against guarantee 5 (`NoObsoleteHold.lean`) with its control. The state `held`
(`TaskHeld`) stays for the owner's stop (`StopOwner`, `workflow/plan_stop.go:291`), kept until INFRA-3570 p-agents (B),
and the stop of a lost role or model (`StopLostRole`, `EngineWrite.stopTask`, `workflow/engine_phase_start.go:454`),
kept until p-agents (A) (LEGION 2026-12-18 15:01Z, `Task.stopCause`); and, by LEGION's ruling of 2026-12-19, for a stop
whose cause the record does not name (`StopUnknown`), which the loader never guesses and whose move is one notice to
the controller.
The proof's invariant keeps `NoOwnerStop` (`Progress.lean`): every held task was stopped for a lost role or model
(`StopLostRole`) or for a cause the record does not establish (`StopUnknown`), and the controller is told, which is
its next move (M7, `NoticeOwed.stopped`; `ProgressClose.free_next`). The statement does not assume it
(`ProgressStated.lean`), and `fact_keeps_progress_step` (`ProgressFinal.lean`) splits on the owner's stop at the
fact's first state or after one of its writes: that branch is a `sorry` naming plan task t-g1-stop (p-agents (B)).
`holds_stalls` is its control on the statement's own terms (`InvL`, `Kept`, `FactActsL`): a task the owner stopped,
which the loader gives, after whose fact the issue has an open task with no next move.

- The lost role's stop of a ready task's start (`HoldWrite`, `EngineWrite.stopTask`) is the one write a constructor
  models that makes a held task (`write_keeps_unheld`); #10082's engine review handler (`EngineWrite.reviewWrite`)
  and the writes no constructor models (`EngineWrite.unlisted`) admit any state, so their two cases are `sorry`s
  naming the stall row and the gap, as in `writeKeeps`. No rule file of the copy writes `held`; they only read it.
- A task the owner stopped has no next move (`stopped_no_move`): `held_cx`, control `held_control`. A task held for a
  lost role or an unknown cause moves where its notice reaches (`lostRole_control`, `unknown_control`), and does not
  where no notice reaches (`unknown_cx`, the planted fault of a copy that owes the controller nothing).
-/

namespace Workflow
namespace Progress
namespace Holds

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
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) : Decidable (NoOwnerStop s) := by unfold NoOwnerStop; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s s' : State) : Decidable (Readmitted s s') := by unfold Readmitted; infer_instance

/-- `Contract` of a concrete state whose tasks need nothing: the needs are acyclic under the rank 0, and every other part
is decided. -/
macro "contract_dec" : tactic =>
  `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> decide +kernel))

/-- `Inv` of a concrete state whose tasks need nothing. -/
macro "inv_dec" : tactic =>
  `(tactic| (unfold Inv; exact ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-! ## Reading no next move -/

/-- A task neither running nor passed, held for no stop the controller can move, has no next move: every case needs it
running or passed, or its stop told to the controller. -/
theorem stopped_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hr : t.state ≠ TaskRunning)
    (hp : t.state ≠ TaskPassed) (hm : ¬ MovableStop t) : ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hr hi.1
  | held _ hs _ _ _ _ _ => exact hr hs
  | report hi _ => exact hr hi.1
  | read ha _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | join hs _ => exact hr hs
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | notice _ hn _ =>
    cases hn with
    | stopped _ _ hms _ _ _ _ _ _ => exact hm hms
    | _ => exact hr ‹Idle t›.1
  | mergeQueued hm => exact hr hm.1.1
  | needsWait hu _ _ _ _ => exact hr hu.1
  | startReady hu _ => exact hr hu.1

/-- A task neither running nor passed has no next move where no notice reaches its recipient: the planted fault of a
copy that tells the controller nothing of a stop (`unknown_cx`). -/
theorem stopped_no_move_unreached {reaches : Notice → Prop} {s : State} {t : Task} (hr : t.state ≠ TaskRunning)
    (hp : t.state ≠ TaskPassed) (hn : ∀ n, ¬ reaches n) : ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hr hi.1
  | held _ hs _ _ _ _ _ => exact hr hs
  | report hi _ => exact hr hi.1
  | read ha _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | join hs _ => exact hr hs
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · exact hp ha
    · exact hr ha.1
  | notice n _ hre => exact hn n hre
  | mergeQueued hm => exact hr hm.1.1
  | needsWait hu _ _ _ _ => exact hr hu.1
  | startReady hu _ => exact hr hu.1

/-- A running task that waits for nothing has no next move where it has started (its place is not 0), nothing is owed
to it, no run of its step is open, and it stands at neither an acceptance nor a merge. -/
theorem idle_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (h0 : t.«at» ≠ 0)
    (hO : ¬ StartOwed s t) (hR : ¬ OpenRunAt s t) (hAcc : phaseAt t ≠ Accepting) (hM : phaseAt t ≠ Merging) :
    ¬ NextMove reaches s t := by
  have hw : t.wait = "" := hI.2
  have hs : t.state = TaskRunning := hI.1
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' _ _ _ _ => rw [hw] at hw'; exact absurd hw' (by decide)
  | report _ hr =>
    obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
    exact hR ⟨r, hr, h1, h2, h3⟩
  | read ha _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide)
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hAcc hp
    | pullRequestElsewhere _ _ hr =>
      obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
      exact hR ⟨r, hr, h1, h2, h3⟩
    | mergedIntoIssueBase _ hp _ _ => exact hM hp
    | closeHeld _ hp _ _ => exact hM hp
    | pullRequestClosed _ hp _ => exact hM hp
    | stopped _ hh _ _ _ _ _ _ _ => rw [hs] at hh; exact absurd hh (by decide)
  | mergeQueued hm => exact hM hm.2.1
  | needsWait hu _ _ _ _ => exact h0 hu.2.2
  | startReady hu _ => exact h0 hu.2.2

/-- A task that waits for its agent has no next move where no held start of it is blocked (`Blocked`): its only move
would be M2, which needs a blocker. -/
theorem held_free_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hs : t.state = TaskRunning)
    (hw : t.wait = WaitAgent) (hB : ∀ i, HeldStart s t i → ¬ Blocked s i) : ¬ NextMove reaches s t := by
  have hni : ¬ Idle t := fun h => absurd (hw.symm.trans h.2) (by decide)
  have hu : ¬ Unstarted t := fun h => absurd (hw.symm.trans h.2.1) (by decide)
  have hna : ¬ Attesting t := fun h => by
    rcases h with h | h
    · rw [hs] at h; exact absurd h (by decide)
    · exact absurd (hw.symm.trans h.2) (by decide)
  intro h
  cases h with
  | owed hi _ => exact hni hi
  | held i _ _ hH hb _ _ _ => exact hB i hH hb
  | report hi _ => exact hni hi
  | read ha _ => exact hna ha
  | join _ hj => exact absurd (hw.symm.trans hj) (by decide)
  | waitsOn ha _ _ => exact hna ha
  | needsWait hu' _ _ _ _ => exact hu hu'
  | notice _ hn _ =>
    cases hn with
    | stopped _ hh _ _ _ _ _ _ _ => rw [hs] at hh; exact absurd hh (by decide)
    | _ => exact hni ‹Idle t›
  | mergeQueued hm => exact hni hm.1
  | startReady hu' _ => exact hu hu'

/-- The only task of a state. -/
def onlyTask (s : State) : Task := s.tasks.getD 0 default

/-- An issue that wants agents whose only task is open with no next move does not progress. -/
theorem not_progressing {reaches : Notice → Prop} {s : State} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s (onlyTask s)) (h : ¬ NextMove reaches s (onlyTask s)) : ¬ Progressing reaches s :=
  fun hp => h (hp hout _ ho)

/-- An issue whose only task has a next move progresses. -/
theorem progressing_one {reaches : Notice → Prop} {s : State} (hs : s.tasks = [onlyTask s])
    (h : NextMove reaches s (onlyTask s)) : Progressing reaches s := by
  intro _ u hu
  have hm := hu.1
  rw [hs, List.mem_singleton] at hm
  rw [hm]
  exact h

/-! ## The states -/

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def implementStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- Task `a` of issue `L-7` (tree `L-1`, generation 3; the plan does not attest) runs the first step of
`[planStep, next]`, its planner's: the run of that step is open in generation 3, its start is owed (`owe_task` 1 and its
`open` 2), and the record's running steps hold its agent. -/
def planning (next : LineStep) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with id := "a", line := [planStep, next], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }],
    owed := [{ effect := 1, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    lastEffect := 2, runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 1, agent := "", claimAgent := "p" }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1,
                   retroOpen := false }] }

/-! ## The held task (R42; the owner's stop and the lost role's) -/

/-- A task that is not held. -/
def Unheld (t : Task) : Prop := t.state ≠ TaskHeld

theorem unheld_of_state {t u : Task} (h : u.state = t.state) (ht : Unheld t) : Unheld u := by
  unfold Unheld at *
  rw [h]
  exact ht

theorem unheld_default : Unheld (default : Task) := by
  unfold Unheld
  decide

theorem unheld_getD {l : List Task} (h : ∀ t ∈ l, Unheld t) (i : Nat) : Unheld (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact unheld_default
  | some t => exact h t (List.mem_of_getElem? hi)

theorem unheld_set {l : List Task} {i : Nat} {x : Task} (h : ∀ t ∈ l, Unheld t) (hx : Unheld x) :
    ∀ t ∈ l.set i x, Unheld t := by
  intro t ht
  rcases List.mem_or_eq_of_mem_set ht with ht | ht
  · exact h t ht
  · rw [ht]
    exact hx

theorem unheld_pointwise {l l' : List Task} (h : ∀ t ∈ l, Unheld t) (hlen : l'.length = l.length)
    (hk : ∀ k, k < l'.length → (l'.getD k default).state = (l.getD k default).state) : ∀ t ∈ l', Unheld t := by
  intro t ht
  obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem ht
  have he := hk k hk'
  have hk'' : k < l.length := hlen ▸ hk'
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some,
    List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk'', Option.getD_some] at he
  exact unheld_of_state he (h _ (List.getElem_mem hk''))

theorem isDone_unheld {t : Task} (h : isDone t = true) : Unheld t := by
  unfold isDone at h
  unfold Unheld
  intro hs
  rw [hs] at h
  revert h
  decide

theorem running_unheld {t : Task} (h : t.state = TaskRunning) : Unheld t := by
  unfold Unheld
  rw [h]
  decide

/-- A held task is outside no part of `Ledger []`: it carries that it is held and waits for nothing
(`Writes.carried_held`). Which stop it is `NoOwnerStop` says, and `Inv` keeps. -/
theorem ledger_held {s : State} (h : Ledger [] s) {t : Task} (ht : t ∈ s.tasks) (hs : t.state = TaskHeld) :
    t.wait = "" := by
  rcases ((h t ht).2.2 List.not_mem_nil).2.1 with hw | ⟨hr, -⟩
  · exact hw
  · rw [hs] at hr; exact absurd hr (by decide)

/-- The lost role's stop of a ready task's start (`EngineWrite.stopTask`): the one write that makes a held task. -/
def HoldWrite (s s' : State) : Prop :=
  ∃ i, i < s.tasks.length ∧ Unstarted (s.tasks.getD i default) ∧
    s' = withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "", stopCause := StopLostRole }

/-- Every engine write that a constructor models, from a state that keeps the invariant within a fact, holds no task,
or is the lost role's stop of a ready task's start in `startReady` (`HoldWrite`, `workflow/engine_phase_start.go:454`):
the one write that makes a held task, which no state meeting `NoHolds` admits and the statement's `AtWrites NoHolds`
split takes (`ProgressFinal.lean`). Every other write keeps every task's state, moves one task to running or to
verifying or done, or (a fresh re-admission, the first plan, the run's first start) leaves every task running at place
0. The writes of #10082's engine review handler (`reviewWrite`) and the writes no constructor models (`unlisted`) admit
any state: each is one `sorry` case, as in `writeKeeps`. -/
theorem write_keeps_unheld {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : ∀ t ∈ s.tasks, Unheld t) : (∀ t ∈ s'.tasks, Unheld t) ∨ HoldWrite s s' := by
  cases hw with
  | readAnswer i inputs digest _ _ _ _ => exact Or.inl (unheld_set h (unheld_of_state rfl (unheld_getD h i)))
  | joinAnswer i head inputs _ => exact Or.inl (unheld_set h (unheld_of_state rfl (unheld_getD h i)))
  | startRun r _ _ => exact Or.inl h
  | runEnd r _ _ => exact Or.inl h
  | gitHub pr linked rows tasks hg =>
    refine Or.inl (unheld_pointwise h hg.2.2.2.1 fun k hk => ?_)
    have he := congrArg Task.state (hg.2.2.2.2 k hk).1
    exact he
  | snapshot ra _ => exact Or.inl h
  | readmit s' hr =>
    refine Or.inl (unheld_pointwise h hr.2.2.1 fun k hk => ?_)
    have he := hr.2.2.2.1 k (hr.2.2.1 ▸ hk)
    dsimp only at he
    have he' := congrArg Task.state he.1
    exact he'
  | readmitFresh s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (hr.2.2.1 t ht).unstarted.1
  | firstPlan s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (hr.2.1 t ht).1
  | runStarted s' hr =>
    refine Or.inl fun t ht => ?_
    exact running_unheld (Writes.runStarted_unstarted hr t ht).1
  | ancestry tasks ha =>
    refine Or.inl (unheld_pointwise h ha.1 fun k hk => ?_)
    have he := congrArg Task.state (ha.2 k hk).1
    exact he
  | engineMove i t _ _ _ hf =>
    rcases hf with ⟨hf, _⟩ | ⟨hr, _⟩
    · exact Or.inl (unheld_set h (isDone_unheld hf))
    · exact Or.inl (unheld_set h (running_unheld hr))
  | wanted out => exact Or.inl h
  | readyJoin i _ hu _ _ =>
    exact Or.inl (unheld_set h (running_unheld (t := joinWaiting (s.tasks.getD i default)) hu.1))
  | moved m _ => exact Or.inl h
  | clearHandoff id rows linked _ => exact Or.inl h
  | stopTask i hi hu => exact Or.inr ⟨i, hi, hu, rfl⟩
  | keepLostStop i hi hs _ => exact absurd hs (h _ (Writes.getD_mem hi))
  | reviewWrite s' =>
    -- SHARED stall: Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1). After-cutover PR: the review handler as an engine write (infra-6532/review-handler). Reached by: `Workflow.Progress.Stalls.reviewWrite_stalls` (ProgressStallsReview.lean)
    sorry
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by: the complete EngineWrite, proved on infra-6532/progress (INFRA-6532 plan task t-progress, dispatch://INFRA-6532/artifact/plan-md#b-t-progress), its own pull request after the cutover. A proof-coverage gap (assumption ledger R-1 and PG-W0: engine writes no constructor models), not a defect main shares.
    sorry

/-- The control: `planning implementStep` without its running step's record, which keeps the invariant. -/
def unheldStart : State := { planning implementStep with runningAgents := [] }

/-- `unheldStart` with task `a` stopped by its owner (`StopOwner`, `workflow/plan_stop.go:291`), as the loader gives it
(`corerun/workflowcore/line.go:209-210`). -/
def heldTask : State :=
  { unheldStart with tasks := unheldStart.tasks.map fun t => { t with state := TaskHeld, stopCause := StopOwner } }

/-- `unheldStart` with task `a` stopped because its role or model is gone (`StopLostRole`, `stopLostRole`,
`workflow/engine_phase_start.go`), as the loader gives it. -/
def lostRoleTask : State :=
  { unheldStart with tasks := unheldStart.tasks.map fun t => { t with state := TaskHeld, stopCause := StopLostRole } }

/-- `unheldStart` with task `a` stopped for a cause the record does not establish (`StopUnknown`, LEGION
2026-12-19; the loader never guesses it from the stop's reason text). -/
def unknownTask : State :=
  { unheldStart with tasks := unheldStart.tasks.map fun t => { t with state := TaskHeld, stopCause := StopUnknown } }

/-- The control: the close changes nothing of task `a` in `unheldStart`, which has M1. -/
theorem held_control :
    Inv unheldStart ∧ FactActs step 300 [] [] unheldStart [] [] ∧
    ∀ reaches, Progressing reaches (factOf step unheldStart [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact progressing_one (by decide +kernel) (NextMove.owed (by decide +kernel) (by decide +kernel))

/-- The owner's stop: the task stays held through the close (the run of its step stays open: `stepStanding` reads
`held` as standing), it carries what it must (`Ledger []`), and it has no next move. It is the one hold
`NoOwnerStop` refuses, so `fact_keeps_progress_step` splits on it. -/
theorem held_cx :
    Contract heldTask ∧ Occupants heldTask ∧ Ledger [] heldTask ∧ ¬ NoOwnerStop heldTask ∧
    FactActs step 300 [] [] heldTask [] [] ∧
    ∀ reaches, ¬ Progressing reaches (factOf step heldTask [] 300 [] []) := by
  refine ⟨by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, ?_, fun reaches => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (stopped_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The control of the lost role's stop**: the same state whose task's stop names its lost role keeps the
invariant, and after its fact the held task's next move is the controller's notice (M7, `NoticeOwed.stopped`),
wherever that notice reaches its recipient. -/
theorem lostRole_control :
    Inv lostRoleTask ∧ FactActs step 300 [] [] lostRoleTask [] [] ∧
    ∀ reaches, (∀ t n, NoticeOwed (factOf step lostRoleTask [] 300 [] []) t n → reaches n) →
      Progressing reaches (factOf step lostRoleTask [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches hR => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · have hn : NoticeOwed (factOf step lostRoleTask [] 300 [] [])
        (onlyTask (factOf step lostRoleTask [] 300 [] []))
        (stoppedNotice (onlyTask (factOf step lostRoleTask [] 300 [] []))) :=
      NoticeOwed.stopped (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl rfl rfl rfl rfl rfl
    exact progressing_one (by decide +kernel) (NextMove.notice _ hn (hR _ _ hn))

/-- **The control of the stop of unknown cause**: the record does not establish why the task was stopped, so the
controller is told once (`workflow/unknown_stop_cause.go`), and that notice is the task's next move. -/
theorem unknown_control :
    Inv unknownTask ∧ FactActs step 300 [] [] unknownTask [] [] ∧
    ∀ reaches, (∀ t n, NoticeOwed (factOf step unknownTask [] 300 [] []) t n → reaches n) →
      Progressing reaches (factOf step unknownTask [] 300 [] []) := by
  refine ⟨by inv_dec, ?_, fun reaches hR => ?_⟩
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel
  · have hn : NoticeOwed (factOf step unknownTask [] 300 [] [])
        (onlyTask (factOf step unknownTask [] 300 [] []))
        (stoppedNotice (onlyTask (factOf step unknownTask [] 300 [] []))) :=
      NoticeOwed.stopped (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl rfl rfl rfl rfl rfl
    exact progressing_one (by decide +kernel) (NextMove.notice _ hn (hR _ _ hn))

/-- **The planted fault**: a copy that tells the controller nothing of the stop. Where no notice reaches its
recipient, the task held for an unknown cause has no next move, so the notice is what moves it. -/
theorem unknown_cx (reaches : Notice → Prop) (hn : ∀ n, ¬ reaches n) :
    ¬ Progressing reaches (factOf step unknownTask [] 300 [] []) :=
  not_progressing (by decide +kernel) (by decide +kernel)
    (stopped_no_move_unreached (by decide +kernel) (by decide +kernel) hn)

/-! ## A re-admission's held starts -/

/-- **A re-admission leaves no held start current**: it ends every wait for an agent (`record/plan.go:1579-1583`) and
leaves no held start of its generation (`Readmitted`; the held starts the next load reads are the open obligations,
each of the generation that opened it, `corerun/workflowcore/settle_inputs.go:99-160`), so after it no task waits for
its agent and no held start is current (`HeldStart`). -/
theorem readmit_ends_waits {s s' : State} (h : Readmitted s s') :
    (∀ t ∈ s'.tasks, t.wait ≠ WaitAgent) ∧ ∀ t i, ¬ HeldStart s' t i := by
  obtain ⟨-, -, hlen, ht, hw, -⟩ := h
  refine ⟨fun t htm => ?_, fun t i hh => ?_⟩
  · obtain ⟨k, hk, rfl⟩ := Writes.mem_getD htm
    have he := ht k (hlen ▸ hk)
    dsimp only at he
    rw [congrArg Task.wait he.1]
    exact Writes.carriedWait_ne _
  · obtain ⟨hi, -, -, hg, -⟩ := hh
    have hm : s'.agentWaiters.getD i default ∈ s'.agentWaiters := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    exact (hw _ hm).1 hg

/-! ## The control of the statement's hold split -/

/-- **The hold split's control** (`fact_keeps_progress_step`, `ProgressFinal.lean`): `heldTask`, whose task the owner
stopped, meets the statement's premises, the loader's contract `InvL` and `Kept` (no evidence); the close alone meets
`FactActsL`; the owner's stop stands; and the fact leaves task `a` open and held, with no next move: guarantee 1 is
false there, so its branch is a `sorry`. -/
theorem holds_stalls :
    InvL heldTask ∧ Kept heldTask ∧ FactActsL step 300 [] [] heldTask [] [] ∧ ¬ NoOwnerStop heldTask ∧
    ∀ reaches, ¬ Progressing reaches (factOf step heldTask [] 300 [] []) := by
  obtain ⟨hC, -, -, hN, hF, hP⟩ := held_cx
  exact ⟨⟨contractL_of hC, by decide +kernel, fun h => absurd h hN⟩, kept_empty rfl, factActsL_of hF, hN, hP⟩

/-- The hold split's control refutes guarantee 1 for the copy's `step`. -/
theorem holds_refutes : ¬ FactKeepsProgress step := fun h => by
  obtain ⟨hI, hK, hF, -, hP⟩ := holds_stalls
  exact hP (fun _ => True) (h (fun _ => True) _ _ _ _ _ hI hK hF (fun _ _ _ => trivial)).2.2

/-! ## The axioms check -/

/-- info: 'Workflow.Progress.Holds.ledger_held' depends on axioms: [propext] -/
#guard_msgs in #print axioms ledger_held
/-- info: 'Workflow.Progress.Holds.write_keeps_unheld' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms write_keeps_unheld
/-- info: 'Workflow.Progress.Holds.lostRole_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lostRole_control
/-- info: 'Workflow.Progress.Holds.unknown_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unknown_control
/-- info: 'Workflow.Progress.Holds.unknown_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unknown_cx
/-- info: 'Workflow.Progress.Holds.held_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_control
/-- info: 'Workflow.Progress.Holds.held_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_cx
/-- info: 'Workflow.Progress.Holds.held_free_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_free_no_move
/-- info: 'Workflow.Progress.Holds.readmit_ends_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readmit_ends_waits
/-- info: 'Workflow.Progress.Holds.holds_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds_stalls
/-- info: 'Workflow.Progress.Holds.holds_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds_refutes

end Holds
end Progress
end Workflow
