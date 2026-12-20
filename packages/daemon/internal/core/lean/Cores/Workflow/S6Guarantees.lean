import Cores.Workflow.C5
import Cores.Workflow.C5Starts
import Cores.Workflow.RevokeRules

/-!
# The guarantees of the S6 requests, over every step

INFRA-6532 S6 (LEGION's decisions of 2026-12-17 23:01Z, 23:11Z and 23:49Z) makes the move back (`backward`), the one
restart of a step's worker (`retry`) and the lost worker (`worker_lost`) rules of the workflow core. Each guarantee is a
property of a step function, so a planted fault can be refuted against it (`Faults/S6*.lean`), and each holds of the
copy's `step` over every state it names:

- G1 `OnMainUnchanged` (LEGION 2026-12-17 22:52Z): no S6 event changes a task whose work is on main (`onMain`, the
  copy's one predicate of it since LEGION's decision of 2026-12-18 00:51Z: its own pull request merged to main, or its
  passed head merged outside it).
- G2 one live start per agent: `step_keeps_one_live_start` (`StartAgentWhole.lean`) over the three events.
- G3 a fresh retry is never lost: `FreshRetryReachesStart` (it re-sends or owes the step's entry fresh, holds its start
  fresh, or finds it held fresh already), and `heldAs_fresh` with `held_starts_kept`: a held start keeps its Fresh
  until a step ends it.
- G4 `LostWorkerOwed` (LEGION 2026-12-17 23:11Z, INFRA-6532 R7 row 179): a failed claim's task always has an owner told.
- G5 `ReturnCountedOnce`: an S6 event raises a task's count of returns by at most one, and by one only as a move back
  that ends the task's run failed and returned.
-/

namespace Workflow

open SettleFrame

/-- A move back, a retry or a lost worker. -/
def S6Event (e : Event) : Prop := e.kind = EventBackward ∨ e.kind = EventRetry ∨ e.kind = EventWorkerLost

theorem kind_ne {e : Event} {k k' : EventKind} (he : e.kind = k) (h : k ≠ k') : (e.kind == k') = false :=
  beq_eq_false_iff_ne.mpr (by rw [he]; exact h)

theorem step_backward_eq (s : State) {e : Event} (he : e.kind = EventBackward) :
    step s e = backward s e.«at» e.backward := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, show (e.kind == EventBackward) = true from beq_iff_eq.mpr he,
    Bool.false_eq_true, ↓reduceIte]

theorem step_retry_eq (s : State) {e : Event} (he : e.kind = EventRetry) : step s e = retry s e.«at» e.retry := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, kind_ne he (k' := EventBackward) (by decide),
    show (e.kind == EventRetry) = true from beq_iff_eq.mpr he, Bool.false_eq_true, ↓reduceIte]

theorem step_workerLost_eq (s : State) {e : Event} (he : e.kind = EventWorkerLost) :
    step s e = workerLost s e.«at» e.workerLost := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, kind_ne he (k' := EventBackward) (by decide),
    kind_ne he (k' := EventRetry) (by decide), show (e.kind == EventWorkerLost) = true from beq_iff_eq.mpr he,
    Bool.false_eq_true, ↓reduceIte]

/-! ## What the move back writes of the tasks -/

/-- The entry of a move back of the task at `ti` to `target`, at a stepping whose tasks are of distinct ids: the task's
count of returns rises by one, and no other task changes. -/
theorem moveBack_tasks (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (n : Notice) (w : StepRecord)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) :
    ((moveBack st ti target reason n w).s.tasks.getD ti default).pass = (st.s.tasks.getD ti default).pass + 1 ∧
    (∀ j, ti ≠ j → (moveBack st ti target reason n w).s.tasks.getD j default = st.s.tasks.getD j default) := by
  let T' : Task := { st.s.tasks.getD ti default with wait := "", «at» := target, pass := (st.s.tasks.getD ti default).pass + 1 }
  have hid : (st.s.tasks.getD ti default).id = T'.id := rfl
  have hti' : (taskIndex st.s.tasks T'.id).1 = ti := by
    rw [← hid, (SettleFrame.taskIndex_nodup hN hti)]
  obtain ⟨-, -, -, hE⟩ := enters hid hti' hti true default reason n
  have hk := RevokeRules.entry_keeps hE hti
  have ho := fun j (hj : ti ≠ j) => RevokeRules.entry_others hE hj
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  rw [emit_eq]
  exact ⟨hk.1, fun j hj => ho j hj⟩

/-- A move back ends the run it left failed, returned to its place, among its effects and before any effect after. -/
theorem ends_in_append (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (n : Notice) (w : StepRecord)
    (post : List Effect) (id : String) (hid : w.task = id) (hne : target ≠ 0) :
    ∃ f ∈ (moveBack st ti target reason n w).effects ++ post, f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧
      f.step.returnedTo ≠ 0 ∧ f.step.task = id := by
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  rw [emit_eq]
  exact ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl, rfl, hne, hid⟩

theorem endingOf_task (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.task = t.id := by
  simp only [endingOf]
  split <;> rfl

/-- A move back nothing refuses raises the count of returns of the task it moves by one and changes no other task. -/
theorem applyBackward_tasks (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward)
    (hN : (s.tasks.map (·.id)).Nodup) (hti : ti < s.tasks.length) :
    ((applyBackward { s, effects := [], «at» := t } ti target b).s.tasks.getD ti default).pass =
        (s.tasks.getD ti default).pass + 1 ∧
    (∀ j, ti ≠ j → (applyBackward { s, effects := [], «at» := t } ti target b).s.tasks.getD j default =
      s.tasks.getD j default) := by
  unfold applyBackward
  dsimp only
  rw [emit_eq]
  dsimp only
  split
  · exact ⟨(moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).1,
      (moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).2⟩
  · exact ⟨(moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).1,
      (moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).2⟩

/-- A move back nothing refuses ends the run of the task it moves failed and returned. -/
theorem applyBackward_ends (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward) (hne : target ≠ 0) :
    ∃ f ∈ (applyBackward { s, effects := [], «at» := t } ti target b).effects, f.kind = EffectEndStep ∧
      f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧ f.step.task = (s.tasks.getD ti default).id := by
  unfold applyBackward
  dsimp only
  rw [emit_eq]
  dsimp only
  split
  · exact ends_in_append _ _ _ _ _ _ _ _ (endingOf_task _ _ _ _ _) hne
  · exact ends_in_append _ _ _ _ _ _ _ _ (endingOf_task _ _ _ _ _) hne

/-! ## G1: no S6 event changes a task whose work is on main -/

/-- G1 over a step function (LEGION, 2026-12-17 22:52Z: no step changes a task whose work is on main, except to close
it): from a state of distinct task ids, a move back, a retry or a lost worker leaves every task whose work is on main
(`onMain`) as it was. -/
def OnMainUnchanged (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), S6Event e → (s.tasks.map (·.id)).Nodup → ∀ j, j < s.tasks.length →
    onMain (s.tasks.getD j default) = true →
    (stepFn s e).1.tasks.getD j default = s.tasks.getD j default

theorem backward_others (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) (j : Nat) :
    (∀ ti target, backwardJudge s b = .applied ti target → ti ≠ j) →
    (backward s t b).1.tasks.getD j default = s.tasks.getD j default := by
  intro hne
  unfold backward
  split
  · rfl
  · rename_i ti target hj
    exact (applyBackward_tasks s t ti target b hN (S6Judge.backwardJudge_applied hj).index).2 j (hne ti target hj)

/-- A task that waits for its agent already is the task its wait for the agent writes. -/
theorem with_wait_agent {t : Task} (h : t.wait = WaitAgent) : { t with wait := WaitAgent } = t := by
  cases t
  simp_all

theorem restartOut_tasks (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since →
      ti < s.tasks.length ∧ (s.tasks.getD ti default).wait = WaitAgent) :
    (restartOut s t j).1.tasks = s.tasks := by
  cases j with
  | refused status code words => rfl
  | nothing => rfl
  | rehold ti start since =>
    obtain ⟨hti, hw⟩ := hrh ti start since rfl
    unfold restartOut
    dsimp only
    rw [waitAgent_eq]
    dsimp only
    rw [forgetRunningAgent_tasks, mootOwed_tasks, SettleFrame.taskIndex_nodup hN hti]
    show s.tasks.set ti { s.tasks.getD ti default with wait := WaitAgent } = s.tasks
    rw [with_wait_agent hw, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some,
      List.set_getElem_self]
  | reowe o => rw [restartOut, owe_eq]
  | resend o => rw [restartOut, emit_eq]

theorem retry_tasks (s : State) (t : Core.Time) (r : Retry) (hN : (s.tasks.map (·.id)).Nodup) :
    (retry s t r).1.tasks = s.tasks :=
  restartOut_tasks s t _ hN fun ti start since hj =>
    ⟨(S6Judge.retryJudge_rehold hj).index, (S6Judge.retryJudge_rehold hj).waits⟩

theorem workerLost_tasks (s : State) (t : Core.Time) (w : WorkerLost) :
    (workerLost s t w).1.tasks = s.tasks := by
  unfold workerLost
  rcases S6Judge.workerLostJudge_shape s w with hj | ⟨o, hj⟩ <;> rw [hj]
  · rfl
  · rw [restartOut, owe_eq]

/-- G1: the copy meets `OnMainUnchanged`. -/
theorem on_main_unchanged : OnMainUnchanged step := by
  intro s e he hN j _ hm
  rcases he with he | he | he
  · rw [step_backward_eq s he]
    refine backward_others s e.«at» e.backward hN j fun ti target hj hij => ?_
    have hM := S6Judge.backwardJudge_applied hj
    subst hij
    rw [hM.notOnMain] at hm
    exact Bool.false_ne_true hm
  · rw [step_retry_eq s he, retry_tasks s e.«at» e.retry hN]
  · rw [step_workerLost_eq s he, workerLost_tasks]

/-! ## G3: a fresh retry is never lost -/

theorem heldStartIn_fresh (gen : Int64) (task : String) (place : Int64) :
    ∀ (l : List AgentWaiter) (acc : Core.Time × Owe × Bool), (heldStartIn gen task place l acc).2.2 = true →
      acc.2.2 = true ∨ ∃ w ∈ l, w.generation = gen ∧ w.task = task ∧ w.place = place ∧ w.episode ≠ 0 ∧
        w.start.fresh = true
  | [], _, h => Or.inl h
  | w :: ws, acc, h => by
    unfold heldStartIn at h
    rcases heldStartIn_fresh gen task place ws _ h with h | ⟨x, hx, hxs⟩
    · split at h
      · rename_i hc
        simp only [Bool.and_eq_true, beq_iff_eq] at hc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at h
        exact Or.inr ⟨w, List.mem_cons_self, hc.1.1, hc.1.2, hc.2, h.1, h.2⟩
      · exact Or.inl h
    · exact Or.inr ⟨x, List.mem_cons_of_mem _ hx, hxs⟩

/-- G3 over a step function (LEGION, 2026-12-17 09:15Z, and its answer to Q5 at 23:01Z): a fresh retry nothing refuses
reaches the start of the task it retries: it re-sends or owes that step's entry fresh, or holds its start fresh, each
an `owe_entry` or an `await_agent` whose owe is fresh, or it changes nothing because that start is held fresh already. -/
def FreshRetryReachesStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Retry), r.fresh = true →
    (∀ f ∈ (stepFn s (NewRetry t r)).2, f.kind ≠ EffectRefuse) →
    (∃ f ∈ (stepFn s (NewRetry t r)).2, (f.kind = EffectOweEntry ∨ f.kind = EffectAwaitAgent) ∧ f.owe.fresh = true ∧
      f.owe.task = (s.tasks.getD (retryScope s r) default).id) ∨
    ((stepFn s (NewRetry t r)) = (s, []) ∧ ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.start.fresh = true ∧
      w.task = (s.tasks.getD (retryScope s r) default).id)

/-- A retry that does nothing, asked fresh, finds its task's start held fresh already. -/
theorem retryJudge_nothing {s : State} {at_ : Core.Time} {r : Retry} (h : retryJudge s at_ r = .nothing)
    (hf : r.fresh = true) : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.start.fresh = true ∧
      w.task = (s.tasks.getD (retryScope s r) default).id := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · split at h
    · rename_i hc
      simp only [hf, Bool.not_true, Bool.false_or] at hc
      unfold heldStart at hc
      rcases heldStartIn_fresh _ _ _ _ _ hc with h0 | ⟨w, hw, -, htask, -, hep, hfr⟩
      · exact absurd h0 (by simp)
      · exact ⟨w, hw, hep, hfr, htask⟩
    · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  · exact absurd h (by simp)

/-- G3: the copy meets `FreshRetryReachesStart`. -/
theorem fresh_retry_reaches_start : FreshRetryReachesStart step := by
  intro s t r hf hn
  have hn' : ∀ f ∈ (retry s t r).2, f.kind ≠ EffectRefuse := by
    rw [step_retry_eq s (e := NewRetry t r) rfl] at hn
    exact hn
  rw [step_retry_eq s (e := NewRetry t r) rfl]
  show (∃ f ∈ (retry s t r).2, _) ∨ (retry s t r = (s, []) ∧ _)
  unfold retry at hn' ⊢
  generalize hj : retryJudge s t r = j at hn' ⊢
  cases j with
  | refused status code words =>
    exact (hn' _ (List.mem_singleton_self _) rfl).elim
  | nothing => exact Or.inr ⟨rfl, retryJudge_nothing hj hf⟩
  | rehold ti start since =>
    have hr := S6Judge.retryJudge_rehold hj
    left
    unfold restartOut
    dsimp only
    rw [waitAgent_eq]
    dsimp only
    refine ⟨_, List.mem_append_right _ (List.mem_cons_self), Or.inr rfl, hr.fresh, ?_⟩
    show (s.tasks.getD ti default).id = _
    rw [hr.scope]
  | reowe o =>
    have ho := S6Judge.retryJudge_owes (Or.inl hj)
    left
    rw [restartOut, owe_eq]
    refine ⟨_, List.mem_cons_self, Or.inl rfl, ho.2.2.1.trans hf, ho.2.2.2.2⟩
  | resend o =>
    have ho := S6Judge.retryJudge_owes (Or.inr hj)
    left
    rw [restartOut, emit_eq]
    exact ⟨_, List.mem_singleton_self _, Or.inl rfl, ho.2.2.1.trans hf, ho.2.2.2.2⟩

/-- G3, kept: a held start the step keeps as it was keeps its Fresh, so with `held_starts_kept` a start held fresh
stays fresh until a step ends it (`Moot`, or `Close` started, whose release owes it fresh: `enterReady`'s `fresh`). -/
theorem heldAs_fresh {effs : List Effect} {x w : AgentWaiter} (h : HeldAs effs x w) : x.start.fresh = w.start.fresh := by
  rcases h with rfl | ⟨h, -⟩
  · rfl
  · rw [h]

/-- G3 over every step: a held start whose start is fresh is, after any step of the copy, held fresh still, or ended
among the step's effects. -/
theorem fresh_held_start_kept (s : State) (e : Event) (w : AgentWaiter) (hw : w ∈ s.agentWaiters)
    (hep : w.episode ≠ 0) (hf : w.start.fresh = true) :
    (∃ x ∈ (step s e).1.agentWaiters, x.episode = w.episode ∧ x.start.fresh = true) ∨
      ∃ f ∈ (step s e).2, EndsStart f s.issue w := by
  by_cases hk : ∃ x ∈ (step s e).1.agentWaiters, HeldAs (step s e).2 x w
  · obtain ⟨x, hx, hxw⟩ := hk
    exact Or.inl ⟨x, hx, hxw.keys.2.2.2, (heldAs_fresh hxw).trans hf⟩
  · exact Or.inr (held_starts_kept s e w hw hep fun x hx hxw => hk ⟨x, hx, hxw⟩)

/-! ## G4: a failed claim's task always has an owner told -/

/-- G4 over a step function (LEGION, 2026-12-17 23:11Z; INFRA-6532 R7, row "a task owed to a desired worker with no
running session"): where the session of the claim whose latest run of a role is the entry a task's step stands on
ended with none running, and the task runs free at that step, the step leaves that entry owed to the claim, and where
the core did not owe it, opens its step obligation, owned by the issue's owner (the architect). -/
def LostWorkerOwed (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (w : WorkerLost) (run : Run), lostRun s w = some run → s.lingers = false →
    s.outOfWorkflow = false → w.claim ≠ "" → run.entry ≠ 0 →
    (entryRun s.runs run.task run.place w.role).1.entry = run.entry → runsFreeAt s.tasks run.task run.place = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role = w.role →
    owes (stepFn s (NewWorkerLost t w)).1.owed w.claim run = true ∧
    (owes s.owed w.claim run = false → ∃ f ∈ (stepFn s (NewWorkerLost t w)).2,
      f.kind = EffectOpen ∧ f.open.kind = ObligationStep ∧ f.open.owner = s.owner)

/-- G4: the copy meets `LostWorkerOwed`. -/
theorem lost_worker_owed : LostWorkerOwed step := by
  intro s t w run hrun hl ho hc he hcur hfree hok hrole
  rw [step_workerLost_eq s (e := NewWorkerLost t w) rfl]
  show owes (workerLost s t w).1.owed w.claim run = true ∧ (_ → ∃ f ∈ (workerLost s t w).2, _)
  cases hown : owes s.owed w.claim run
  · have hcond : (run.entry == 0 || (entryRun s.runs run.task run.place w.role).1.entry != run.entry ||
        !runsFreeAt s.tasks run.task run.place || owes s.owed w.claim run ||
        !(stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 ||
        (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role != w.role) = false := by
      simp only [List.getD_eq_getElem?_getD] at hok hrole
      simp [he, hcur, hfree, hown, hok, hrole]
    have h0 : (s.lingers || s.outOfWorkflow || w.claim == "") = false := by simp [hl, ho, hc]
    have hj : workerLostJudge s w = .reowe { (default : Owe) with
        claim := w.claim, role := w.role, task := run.task, place := run.place,
        phase := (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.phase,
        entry := run.entry, movedBack := run.movedBack } := by
      unfold workerLostJudge
      rw [if_neg (by rw [h0]; decide), hrun]
      dsimp only
      rw [if_neg (by rw [hcond]; decide)]
    unfold workerLost
    rw [hj]
    simp only [restartOut]
    rw [owe_eq]
    refine ⟨?_, fun _ => ⟨_, List.mem_append_right _ (List.mem_cons_of_mem _ (List.mem_singleton_self _)), rfl, rfl,
      rfl⟩⟩
    rw [owes_eq_any, List.any_append]
    simp
  · refine ⟨?_, fun h => absurd h (by simp)⟩
    unfold workerLost
    rcases S6Judge.workerLostJudge_shape s w with hj | ⟨o, hj⟩ <;> rw [hj]
    · exact hown
    · simp only [restartOut]
      rw [owe_eq, owes_eq_any, List.any_append]
      rw [owes_eq_any] at hown
      simp [hown]

/-! ## G5: each return counts exactly once -/

/-- G5 over a step function: from a state of distinct task ids, an S6 event leaves each task's count of returns as it
was, or raises it by one exactly where it is a move back that ends that task's run failed and returned to a place. -/
def ReturnCountedOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), S6Event e → (s.tasks.map (·.id)).Nodup → ∀ j, j < s.tasks.length →
    ((stepFn s e).1.tasks.getD j default).pass = (s.tasks.getD j default).pass ∨
    (e.kind = EventBackward ∧ ((stepFn s e).1.tasks.getD j default).pass = (s.tasks.getD j default).pass + 1 ∧
      ∃ f ∈ (stepFn s e).2, f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧
        f.step.task = (s.tasks.getD j default).id)

/-- G5: the copy meets `ReturnCountedOnce`. -/
theorem return_counted_once : ReturnCountedOnce step := by
  intro s e he hN j hj
  rcases he with he | he | he
  · rw [step_backward_eq s he]
    unfold backward
    split
    · exact Or.inl rfl
    · rename_i ti target hjd
      have hm := S6Judge.backwardJudge_applied hjd
      have hne : target ≠ 0 := by
        intro h0
        have hp := hm.pos
        rw [h0] at hp
        exact absurd hp (by decide)
      have hA := applyBackward_tasks s e.«at» ti target e.backward hN hm.index
      by_cases hij : ti = j
      · subst hij
        exact Or.inr ⟨he, hA.1, applyBackward_ends s e.«at» ti target e.backward hne⟩
      · exact Or.inl (hA.2 j hij ▸ rfl)
  · rw [step_retry_eq s he, retry_tasks s e.«at» e.retry hN]
    exact Or.inl rfl
  · rw [step_workerLost_eq s he, workerLost_tasks]
    exact Or.inl rfl

/-- info: 'Workflow.on_main_unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_unchanged
/-- info: 'Workflow.fresh_retry_reaches_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_retry_reaches_start
/-- info: 'Workflow.fresh_held_start_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_held_start_kept
/-- info: 'Workflow.lost_worker_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lost_worker_owed
/-- info: 'Workflow.return_counted_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_counted_once

end Workflow
