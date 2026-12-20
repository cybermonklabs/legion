import Cores.Workflow.NoObsoleteHoldHandLoop
import Cores.Workflow.NoObsoleteHoldCompose
import Cores.Workflow.C5Answers
import Cores.Workflow.SettleRules

/-!
# No obsolete hold: the hand-on and the engine's close acts

The fact's hand-on is the `AgentAvailable` of the issue's generation (`agentAvailable … none`): it withdraws each
stale held start, then starts each held start that is ready (`agentWaitReady`). Before it, the close applies the
engine's acts (`Progress.CloseAct`); afterward, the apply's own end applies the run-start and run-end acts
(`Progress.AvailAct`). The three theorems state what these stages leave.

For an unchanged task, the close keeps what its reasons read (`NoObsoleteHoldHandReads.lean`). A ready task is idle or
waits for its join; the engine's lost-role stop has that stop as its reason. A hand-off can also leave its task waiting
for its agent. The apply's end writes only open runs, owed starts and the effect counter.

The heart of the hand-on is `Release.skip_stays` (`NoObsoleteHoldHandLoop.lean`): a release only adds blockers. A
held start the loop found not ready, because another task runs its agent or an earlier held start of that agent
waits, stays not ready when a later held start is released: the released task's step now runs the agent, under the
names every live held start of that task recorded. So every held start the loop passed is not ready at its end, and
each task still waiting for its agent has one (`HoldContract.backed`), which is R6's reason (`AgentBusy`).
-/

namespace Workflow.NoObsoleteHold.Hand

open Workflow SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A step that keeps the reasons -/

theorem keepsReasons_of {p q : State} (hg : q.generation = p.generation) (ho : q.outOfWorkflow = p.outOfWorkflow)
    (h : ∀ t ∈ q.tasks, ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent) →
      (t.state = TaskRunning ∧ t.wait = "") ∨ (t ∈ p.tasks ∧ ReadsKept p q t)) : KeepsReasons p q :=
  ⟨hg, ho, fun t ht hw => (h t ht hw).elim Or.inl fun ⟨hm, hr⟩ =>
    Or.inr (Or.inr (Or.inr ⟨hm, (hr.reasons hw).1, (hr.reasons hw).2⟩))⟩

/-- A step that writes no task, no row, no run, no evidence and not the attests keeps what the reasons read. -/
theorem readsKept_same {p q : State} {t : Task} (ht : q.tasks = p.tasks) (ha : q.attests = p.attests)
    (he : q.evidence = p.evidence) (hr : q.rows = p.rows) (hn : q.runs = p.runs) : ReadsKept p q t :=
  ⟨by rw [ht], ha, he, fun _ _ => by rw [hr], by rw [hn]⟩

/-- Ending runs changes only the open runs, owes and effect counter of the state. -/
theorem endOverRuns_frame (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s =
      { st.s with openRuns := (endOverRuns st starting).s.openRuns,
                  owed := (endOverRuns st starting).s.owed,
                  lastEffect := (endOverRuns st starting).s.lastEffect } := by
  have h := SettleRules.runsEnded_endOverRuns st starting
  unfold SettleRules.RunsEnded at h
  rw [h]

/-- A task waiting for its agent has no reason but its busy agent. -/
theorem agentBusy_of_reason {s : State} {t : Task} (hw : t.state = TaskRunning ∧ t.wait = WaitAgent)
    (hr : HoldReason s t) : AgentBusy s t := by
  rcases hr with h | h | h | h | h | h | h | h | h
  · exact h
  · exact absurd (hw.2.symm.trans h.2.1) (by decide)
  · exact absurd (hw.2.symm.trans h.2.1) (by decide)
  · exact absurd (hw.2.symm.trans h.2.1) (by decide)
  · exact absurd (hw.2.symm.trans h.2.1) (by decide)
  · exact absurd (hw.1.symm.trans h.1) (by decide)
  · exact absurd (hw.1.symm.trans h.1) (by decide)
  · exact absurd (hw.1.symm.trans h.1) (by decide)
  · exact absurd (hw.1.symm.trans h.1) (by decide)

/-- A task waiting for its agent is never one the settle's next pass would act on. -/
theorem not_unsettled_of_waiting {s : State} {t : Task} (hw : t.state = TaskRunning ∧ t.wait = WaitAgent) :
    ¬ Unsettled s t := by
  rintro (h | h | h)
  · exact absurd (hw.1.symm.trans h.1) (by decide)
  · exact absurd (hw.1.symm.trans h.1) (by decide)
  · exact absurd (hw.2.symm.trans h.2.1) (by decide)

/-- The no-obsolete-hold predicates do not read the run end's mutable fields: a task not waiting for its agent keeps
its reasons and exclusion by `ReadsKept`, and a task waiting for its agent keeps its busy agent, which reads the held
starts, the tasks, the running agents, the generation and the owner's architect alone. -/
theorem runFields_except (p : State) (runs : List OpenRun) (owed : List Owed) (last : Core.EffectID)
    (h : NoObsoleteHoldExcept p) :
    NoObsoleteHoldExcept { p with openRuns := runs, owed := owed, lastEffect := last } := by
  intro t ht hh
  have hk : ReadsKept p { p with openRuns := runs, owed := owed, lastEffect := last } t :=
    readsKept_same rfl rfl rfl rfl rfl
  by_cases hw : t.state = TaskRunning ∧ t.wait = WaitAgent
  · rcases h t ht hh with hr | hu
    · exact Or.inl (Or.inl (agentBusy_of_reason (s := p) hw hr))
    · exact absurd hu (not_unsettled_of_waiting hw)
  · rcases h t ht hh with hr | hu
    · exact Or.inl ((hk.reasons hw).1 hr)
    · exact Or.inr ((hk.reasons hw).2 hu)

/-- The nested settle-start leaves the run end frame. -/
theorem settleStart_frame (p : State) (at_ : Core.Time) (start : StartPlace) :
    (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1 =
      { p with
        openRuns := (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1.openRuns,
        owed := (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1.owed,
        lastEffect := (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1.lastEffect } := by
  rw [step_settleStart_eq (by rfl)]
  exact endOverRuns_frame _ _

/-- Clearing another task's rows leaves a row lookup at this task unchanged. -/
theorem rowOf_cleared_ne {p : State} {id other : String} {rows : List Row} {linked : List PullRequest}
    (h : Progress.HandoffCleared p id rows linked) (hne : id ≠ other) (pl : Int64) (role : String) :
    rowOf rows other pl role = rowOf p.rows other pl role := by
  have key : ∀ (xs ys : List Row), xs.length = ys.length →
      (∀ k, k < xs.length → xs.getD k default = ys.getD k default ∨
        ((ys.getD k default).task = id ∧
          xs.getD k default = { Progress.clearedRow (ys.getD k default) with
            reviews := (xs.getD k default).reviews })) →
      rowOf xs other pl role = rowOf ys other pl role := by
    intro xs
    induction xs with
    | nil =>
      intro ys hl _
      cases ys with
      | nil => rfl
      | cons _ _ => simp at hl
    | cons x xs ih =>
      intro ys hl hs
      cases ys with
      | nil => simp at hl
      | cons y ys =>
        have h0 := hs 0 (by simp)
        simp only [List.getD_cons_zero] at h0
        have ht : rowOf xs other pl role = rowOf ys other pl role := by
          apply ih ys (by simpa using hl)
          intro k hk
          have hk' := hs (k + 1) (by simpa using hk)
          simpa using hk'
        rw [rowOf_cons, rowOf_cons, ht]
        rcases h0 with h0 | ⟨hid, h0⟩
        · rw [h0]
        · have hx : x.task = id := by rw [h0]; exact hid
          have hy : (y.task == other) = false := by rw [hid]; simpa using hne
          have hx' : (x.task == other) = false := by rw [hx]; simpa using hne
          simp [hx', hy]
  exact key rows p.rows h.1 h.2.1

/-! ## The engine's acts inside a close -/

/-- The wait path of a hand-off (`AwaitAgentRepeat.held`) writes only the owed starts, the running agents, the held
starts, the effect counter and the task's wait, which becomes its agent's. -/
theorem held_frame (p : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : (p.tasks.getD ti default).id = start.task) (hA : (p.tasks.getD ti default).«at» = start.place)
    (hRs : step.role = start.role) (hPs : step.phase = start.phase) :
    AwaitFrame p (AwaitAgentRepeat.held p at_ start ti step since).s ∧
      (AwaitAgentRepeat.held p at_ start ti step since).s.tasks =
        putTask p.tasks (taskIndex p.tasks (p.tasks.getD ti default).id).1
          { p.tasks.getD ti default with wait := WaitAgent } := by
  unfold AwaitAgentRepeat.held
  generalize p.tasks.getD ti default = t at hT hA ⊢
  have hq := keeps_forgetRunningAgent (mootOwed { s := p, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id
  have hframe : AwaitFrame p (forgetRunningAgent (mootOwed { s := p, effects := [], «at» := at_ }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id).s :=
    (AwaitFrame.mootOwed { s := p, effects := [], «at» := at_ } _ _).trans (AwaitFrame.forgetRunningAgent _ _)
  have htasks : (forgetRunningAgent (mootOwed { s := p, effects := [], «at» := at_ }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id).s.tasks =
      p.tasks := by rw [hq.tasks, mootOwed_eq]
  obtain ⟨-, hfr, htk, -⟩ := waitAgent_holds (forgetRunningAgent (mootOwed { s := p, effects := [], «at» := at_ }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded) t.id)
    t step start since rfl rfl rfl rfl rfl hT hA hRs hPs (fun x hx => by
      rw [hq.effects, mootOwed_eq] at hx
      simp only [List.nil_append] at hx
      exact (mem_emitted_moot hx).1)
  exact ⟨hframe.trans hfr, by rw [htk, htasks]⟩

/-- A hand-off meeting the runner's guard keeps the reasons: it changes nothing; or owes its task's start at once,
which writes the rows and runs of that task alone, the task standing idle or waiting for its agent; or holds the
start, its task now waiting for its agent. -/
theorem handOff_keeps (p : State) (at_ : Core.Time) (start : Owe) (hp : HoldContract p)
    (hg : EventGuard p (NewAwaitAgent at_ start)) : KeepsReasons p (step p (NewAwaitAgent at_ start)).1 := by
  rw [step_awaitAgent_eq rfl]
  show KeepsReasons p (awaitAgent p at_ start).1
  rcases AwaitAgentRepeat.awaitAgent_cases p at_ start with h | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩
  · rw [h]
    exact KeepsReasons.refl p
  all_goals
    rw [h]
    dsimp only
    obtain ⟨hti, hst, hat, hrun, hrole, hph, -⟩ := hT
    have hf : (taskIndex p.tasks start.task).2 = true := by rw [hti]
    obtain ⟨hlt, hmem, hid⟩ := C5Frames.taskIndex_found hf
    rw [hti] at hlt hmem hid
    dsimp only at hlt hmem hid
    obtain ⟨-, -, hw, hm0⟩ := hg rfl _ hmem hid
    have hm : stp.phase ≠ Merging := by
      have hm1 : (stepAt (p.tasks.getD ti default) start.place).1.phase ≠ Merging := hm0
      rw [hst] at hm1
      exact hm1
  · -- the start owed at once
    unfold AwaitAgentRepeat.owes
    obtain ⟨R, L, O, E, hR, heq⟩ := enterReady_held { s := p, effects := [], «at» := at_ } (p.tasks.getD ti default)
      stp start.claim start.movedBack start.report start.reason start.failed hm
    rw [heq]
    refine keepsReasons_of rfl rfl fun t' ht' hw' => ?_
    by_cases hii : t'.id = (p.tasks.getD ti default).id
    · have he := eq_of_id hp.ids ht' hmem hii
      rw [he] at hw' ⊢
      rcases hw with hw | hw
      · exact Or.inl ⟨hrun, hw⟩
      · exact absurd ⟨hrun, hw⟩ hw'
    · exact Or.inr ⟨ht', ⟨rfl, rfl, rfl, fun pl r => rowOf_agentRows_ne (Ne.symm hii) pl r,
        ran_putRun_ne (by rw [hR]; exact Ne.symm hii) _⟩⟩
  · -- the start held, its task waiting for its agent
    obtain ⟨hfr0, htk⟩ := held_frame p at_ start ti stp since hid hat hrole hph
    generalize AwaitAgentRepeat.held p at_ start ti stp since = H at hfr0 htk
    have hfr : H.s = { p with
        owed := H.s.owed, runningAgents := H.s.runningAgents, tasks := H.s.tasks,
        agentWaiters := H.s.agentWaiters, lastEffect := H.s.lastEffect } := hfr0
    have hk : (taskIndex p.tasks (p.tasks.getD ti default).id).1 = ti := by rw [hid, hti]
    rw [hk] at htk
    refine keepsReasons_of (by rw [hfr]) (by rw [hfr]) fun t' ht' hw' => ?_
    rw [htk] at ht'
    rcases List.mem_or_eq_of_mem_set ht' with ht'' | rfl
    · refine Or.inr ⟨ht'', ⟨by rw [htk]; exact map_set_same rfl, by rw [hfr], by rw [hfr],
        fun pl r => by rw [hfr], by rw [hfr]⟩⟩
    · exact absurd ⟨hrun, rfl⟩ hw'

/-- Each engine act inside a close, a hand-off meeting the runner's guard, keeps the reasons: a run's end or start
and the running steps read again write none of what they read; a ready task's move to its first step leaves it idle
and every other task as it was; a hand-off is `handOff_keeps`. -/
theorem close_act_keeps : CloseActKeeps := by
  intro p a hp hca hg _
  cases hca with
  | runEnd r => exact keepsReasons_of rfl rfl fun t ht _ => Or.inr ⟨ht, readsKept_same rfl rfl rfl rfl rfl⟩
  | startRun r => exact keepsReasons_of rfl rfl fun t ht _ => Or.inr ⟨ht, readsKept_same rfl rfl rfl rfl rfl⟩
  | settleStart at_ start =>
    change KeepsReasons p (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1
    rw [settleStart_frame p at_ start]
    exact keepsReasons_of rfl rfl fun t ht _ => Or.inr ⟨ht, readsKept_same rfl rfl rfl rfl rfl⟩
  | snapshot ra => exact keepsReasons_of rfl rfl fun t ht _ => Or.inr ⟨ht, readsKept_same rfl rfl rfl rfl rfl⟩
  | readyMove i hi hu hneeds =>
    refine keepsReasons_of rfl rfl fun t ht _ => ?_
    dsimp only [Progress.applyAct, Progress.withTask] at ht ⊢
    rcases List.mem_or_eq_of_mem_set ht with ht | rfl
    · exact Or.inr ⟨ht, ⟨map_set_same rfl, rfl, rfl, fun _ _ => rfl, rfl⟩⟩
    · exact Or.inl ⟨hu.1, hu.2.1⟩
  | readyJoin i hi hu hneeds hstep =>
    refine ⟨rfl, rfl, fun t ht hw => ?_⟩
    dsimp only [Progress.applyAct, Progress.withTask] at ht ⊢
    rcases List.mem_or_eq_of_mem_set ht with ht | rfl
    · have hr : ReadsKept p (Progress.withTask p i (Progress.joinWaiting (p.tasks.getD i default))) t :=
        ⟨map_set_same rfl, rfl, rfl, fun _ _ => rfl, rfl⟩
      exact Or.inr (Or.inr (Or.inr ⟨ht, (hr.reasons hw).1, (hr.reasons hw).2⟩))
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inl ⟨hu.1, rfl, hstep⟩))))
  | moved m =>
    exact keepsReasons_of rfl rfl fun t ht _ => Or.inr ⟨ht, readsKept_same rfl rfl rfl rfl rfl⟩
  | clearHandoff i rows linked hi hrun hatt hc =>
    refine ⟨rfl, rfl, fun t ht hw => ?_⟩
    dsimp only [Progress.applyAct] at ht ⊢
    have hmem : p.tasks.getD i default ∈ p.tasks := getD_mem_of_lt hi
    by_cases hid : t.id = (p.tasks.getD i default).id
    · have he := eq_of_id hp.ids ht hmem hid
      subst t
      rcases hp.waits _ hmem hrun with h | h | h | h
      · exact Or.inl ⟨hrun, h⟩
      · exact absurd ⟨hrun, h⟩ hw
      · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inl ⟨hrun, h, hp.joins _ hmem hrun h⟩))))
      · exact absurd h hatt
    · have hr : ReadsKept p { p with rows, linked } t :=
        ⟨rfl, rfl, rfl, fun pl r => rowOf_cleared_ne hc (Ne.symm hid) pl r, rfl⟩
      exact Or.inr (Or.inr (Or.inr ⟨ht, (hr.reasons hw).1, (hr.reasons hw).2⟩))
  | mergeForward i pm tm hi hrun hatt =>
    refine ⟨rfl, rfl, fun t ht hw => ?_⟩
    dsimp only [Progress.applyAct, Progress.mergeForwarded] at ht ⊢
    rcases List.mem_or_eq_of_mem_set ht with ht | rfl
    · have hr : ReadsKept p (Progress.mergeForwarded p i pm tm) t :=
        ⟨map_set_same rfl, rfl, rfl, fun _ _ => rfl, rfl⟩
      exact Or.inr (Or.inr (Or.inr ⟨ht, (hr.reasons hw).1, (hr.reasons hw).2⟩))
    · have hmem : p.tasks.getD i default ∈ p.tasks := getD_mem_of_lt hi
      rcases hp.waits _ hmem hrun with h | h | h | h
      · exact Or.inl ⟨hrun, h⟩
      · exact absurd ⟨hrun, h⟩ hw
      · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inl
          ⟨hrun, h, hp.joins (p.tasks.getD i default) hmem hrun h⟩))))
      · exact absurd h hatt
  | stop i hi hu =>
    have hf : form { p.tasks.getD i default with state := TaskHeld, wait := "", stopCause := StopLostRole } =
        form (p.tasks.getD i default) := by
      generalize p.tasks.getD i default = u at hu ⊢
      have hs : u.state = TaskRunning := hu.1
      simp [form, view, inputDone, isDone, standsOnMain, stepsPassed, hs,
        TaskRunning, TaskHeld, TaskPassed, TaskVerifying, TaskDone]
    refine ⟨rfl, rfl, fun t ht hw => ?_⟩
    dsimp only [Progress.applyAct, Progress.withTask] at ht ⊢
    rcases List.mem_or_eq_of_mem_set ht with ht | rfl
    · have hr : ReadsKept p
          (Progress.withTask p i { p.tasks.getD i default with state := TaskHeld, wait := "",
                                                               stopCause := StopLostRole }) t :=
        ⟨map_set_same hf, rfl, rfl, fun _ _ => rfl, rfl⟩
      exact Or.inr (Or.inr (Or.inr ⟨ht, (hr.reasons hw).1, (hr.reasons hw).2⟩))
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        (Or.inr (Or.inl ⟨rfl, rfl⟩))))))))))
  | handOff at_ start => exact handOff_keeps p at_ start hp (hg _ rfl)

/-- The run-end acts after the hand-on do not change any field the guarantee reads. -/
theorem avail_act_keeps : AvailActKeeps := by
  intro p a _ ha hn
  cases ha with
  | runEnd r => exact runFields_except p _ _ _ hn
  | startRun r => exact runFields_except p _ _ _ hn
  | settleStart at_ start =>
    have hf := settleStart_frame p at_ start
    change NoObsoleteHoldExcept (step p (NewSettleStartAgain at_ start.task start.place start.entry start.role)).1
    rw [hf]
    exact runFields_except p _ _ _ hn

/-- info: 'Workflow.NoObsoleteHold.Hand.endOverRuns_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOverRuns_frame
/-- info: 'Workflow.NoObsoleteHold.Hand.runFields_except' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFields_except
/-- info: 'Workflow.NoObsoleteHold.Hand.settleStart_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_frame
/-- info: 'Workflow.NoObsoleteHold.Hand.rowOf_cleared_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowOf_cleared_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.avail_act_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms avail_act_keeps

/-- info: 'Workflow.NoObsoleteHold.Hand.keepsReasons_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepsReasons_of
/-- info: 'Workflow.NoObsoleteHold.Hand.readsKept_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readsKept_same
/-- info: 'Workflow.NoObsoleteHold.Hand.held_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_frame
/-- info: 'Workflow.NoObsoleteHold.Hand.handOff_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handOff_keeps
/-- info: 'Workflow.NoObsoleteHold.Hand.close_act_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_act_keeps

/-! ## The hand-on of the issue's generation -/

/-- After the `AgentAvailable` of the issue's generation the issue is as much in the workflow as it was; every task
waiting for its agent has a held start of its own that cannot start (`HoldContract.backed` gives the held start, which
the walk passed and found not ready, and no later release made ready, `Release.skip_stays`); and every other task was
released, or is as it was, what its reasons read kept. -/
theorem hand_on_leaves : HandOnLeaves := by
  intro x at_ hx hy
  rw [step_agentAvailable] at hy ⊢
  obtain ⟨n0, i, L⟩ := hand_on_inv x at_ hx
  generalize (agentAvailable x at_ x.generation none).1 = y at hy L ⊢
  have hiy : i = y.agentWaiters.length := by have := L.count; omega
  refine ⟨L.out, fun t ht hrun hw => ?_, fun t ht hw => ?_⟩
  · obtain ⟨j, hj, hheld⟩ := hy.backed t ht hrun hw
    refine ⟨hrun, hw, j, hj, hheld, ?_⟩
    obtain ⟨-, -, -, hep, hgen, hst⟩ := hheld
    rcases L.skip j (hiy ▸ hj) with h0 | hg | hs | hnr
    · exact absurd h0 hep
    · exact absurd (hgen.trans L.gen) hg
    · exact absurd hst hs
    · exact hnr
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
    have hget : y.tasks.getD k default = y.tasks[k] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
    rcases L.tasks k with h1 | ⟨hr, -, h1⟩
    · rw [hget] at h1
      have hkx : k < x.tasks.length := L.len ▸ hk
      obtain ⟨hrows, hruns⟩ := L.keep k hkx (hget.trans h1)
      have hR : ReadsKept x y y.tasks[k] :=
        ⟨L.forms, L.attests, L.evidence, by rw [h1]; exact hrows, by rw [h1]; exact hruns _⟩
      exact Or.inr (Or.inr ⟨h1 ▸ getD_mem_of_lt hkx, (hR.reasons hw).1, (hR.reasons hw).2⟩)
    · rw [hget] at h1
      rw [h1]
      exact Or.inl ⟨hr, rfl⟩

/-- info: 'Workflow.NoObsoleteHold.Hand.hand_on_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hand_on_leaves

end Workflow.NoObsoleteHold.Hand
