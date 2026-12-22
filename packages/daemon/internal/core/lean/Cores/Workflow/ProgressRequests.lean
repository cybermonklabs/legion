import Cores.Workflow.ProgressEventsWhole
import Cores.Workflow.ProgressReport
import Cores.Workflow.ProgressWrites
import Cores.Workflow.S6Judge

/-!
# A move back, a retry and a lost worker keep the invariant within a fact

The events of the core's S6 requests: `EventKeeps
step k` (`Progress.lean`) for `EventBackward`, `EventRetry` and `EventWorkerLost`, each reduced to what a move or an owe
keeps (`ProgressEntry`, `ProgressEntryMoves`). Guarantee 1 reads them as it reads every other event: the event keeps
`InvAt` within its fact, and the fact's close leaves each open task its next move (`Close.closeProgress_step`).

- `EventBackward` (`backward`): a refusal adds one effect. A move nothing refuses (`S6Judge.Moves`: a running task at a
  step of its line, moved to an earlier place of its line) puts the task, its wait cleared, at that place, exempt, and
  enters it moved back (`moveBack_keeps`, `enter_keeps`): the work it reopens has its start owed there (M1), held for
  its busy agent (M2), or its owner told (M7: the sign-off, or its own pull request merged into the issue's base); at a
  merge the move takes, it is verifying. The carried defects, the run's end and the posted reason are effects alone; a
  move that holds its start for children posts no reason.
- `EventRetry` and `EventWorkerLost` (`restartOut`): a refusal, nothing, a re-send (an effect alone), an owe of the
  entry the step stands on (M1), or a lost worker's stop at its bound (the architect told, an effect alone): the entry
  of a run of the record of the owe's task, place and role (`retryJudge_run`, `workerLostJudge_run`), so the owe keeps
  `EntriesBelow`, and `OwesApart` by `RunsApart`; a lost worker's point is kept in `State.lostWorkers`, which no part
  of the invariant reads (`fr_keepLost`). A fresh retry of a task waiting for its agent holds its start again
  (`rehold_keeps`): the owes of its step withdrawn, its occupant forgotten, and its start held as the busy hand-off
  holds one (`waitAgent_keeps`, M2). `waitAgent` writes the task waiting for its agent whatever wait it had, so it holds
  the start of a task that waits for its agent as it holds the start of that task waiting for nothing
  (`waitAgent_unwaited`). A retry of a step no run of it has entered enters the task, which runs free there, as a
  move's entry does (`enter_keeps`, fresh as the retry asks). A retry whose step an open child holds waits on open
  children, which no state of the invariant has (`NoHolds`).
-/

namespace Workflow.ProgressRequests

open Workflow Progress ProgressEntry

/-! ## The events -/

theorem step_backward {s : State} {e : Event} (hk : e.kind = EventBackward) :
    step s e = backward s e.«at» e.backward := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
    EventSettleStart, EventWorkPoint, EventBackward]

theorem step_retry {s : State} {e : Event} (hk : e.kind = EventRetry) :
    step s e = restartOut s e.«at» (retryJudge s e.«at» e.retry) := by
  simp [step, hk, retry, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint, EventBackward, EventRetry]

theorem step_workerLost {s : State} {e : Event} (hk : e.kind = EventWorkerLost) :
    step s e = restartOut s e.«at» (workerLostJudge s e.«at» e.workerLost) := by
  simp [step, hk, workerLost, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint, EventBackward, EventRetry, EventWorkerLost]

/-- None of the three events owes the fact a start or gives one. -/
theorem pendAfter_request {P : List (String × Int64)} {e : Event}
    (hk : e.kind = EventBackward ∨ e.kind = EventRetry ∨ e.kind = EventWorkerLost) : pendAfter P e = P := by
  rcases hk with hk | hk | hk <;>
    simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventBackward, EventRetry, EventWorkerLost]

/-! ## The move back -/

theorem grows_moveBack (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (ended : Notice)
    (worked : StepRecord) : ProgressEntry.Grows st (moveBack st ti target reason ended worked) := by
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  exact ((ProgressEntry.grows_putTask _ _ _).trans (ProgressEntry.grows_enter _ _ _ _ _ _)).trans
    (ProgressEntry.grows_emit _ _)

/-- `moveBack` keeps the invariant: the running task at `ti`, its wait cleared, is put exempt at `target`, a step of
its line, and entered there moved back (`enter_keeps`); its exemptions leave the list. -/
theorem moveBack_keeps {P Q : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning) {target : Int64}
    (htarget : (stepAt (st.s.tasks.getD ti default) target).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (reason : String) (ended : Notice)
    (worked : StepRecord) : ProgressEntry.Keeps Q (moveBack st ti target reason ended worked) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_moveBack st ti target reason ended worked))
  have hc := (ProgressEntry.invAt_iff.mp hI).1
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := ProgressEntry.getD_mem hi
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  refine ProgressEntry.emit_keeps ?_ _
  generalize hT0 : st.s.tasks.getD ti default = T at hrun htarget hPQ hTm ⊢
  have hK1 : ProgressEntry.Keeps ((T.id, target) :: P)
      { st with s.tasks := putTask st.s.tasks ti { T with wait := "", «at» := target, pass := T.pass + 1 } } := by
    refine ProgressEntry.putTask_keeps (Or.inr hI) hi _ (by rw [hT0]) (by rw [hT0]) (by rw [hT0]) ?_ ?_ ?_
      (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
    · intro _
      refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hrun]; decide)
    · exact ProgressEntry.always_of_ne (by dsimp only; rw [hrun]; decide)
    · intro _ _ _ _
      exact Or.inl ⟨⟨hrun, rfl⟩, htarget⟩
  refine ProgressEntry.enter_keeps hK1 (by simpa [putTask] using hi) (ProgressEntry.getD_putTask_self hi _) hrun rfl
    htarget List.mem_cons_self ?_ true default reason ended
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ x hx hne

/-- A move back nothing refuses keeps the invariant: the moved time and the carried defects keep every field it reads,
the task moves back (`moveBack_keeps`), and the reason, where the move holds no start for children, is an effect. -/
theorem applyBackward_keeps {P : List (String × Int64)} {s : State} {at_ : Core.Time} {b : Backward} {ti : Nat}
    {target : Int64} (h : InvAt P s) (hm : S6Judge.Moves s b ti target) :
    ProgressEntry.Keeps P (applyBackward { s, effects := [], «at» := at_ } ti target b) := by
  have hM : ProgressEntry.Keeps P { ({ s, effects := [], «at» := at_ } : Stepping) with s.movedAt := at_ } :=
    (ProgressEntry.Keeps.start h).fr (ProgressEntry.fr_movedAt { s, effects := [], «at» := at_ } at_)
  have htarget := ProgressReport.stepAt_before hm.onLine hm.pos hm.earlier
  have hpost : ∀ (M : Stepping) (c : Bool) (e : Effect), ProgressEntry.Keeps P M →
      ProgressEntry.Keeps P (if c = true then M else (emit M e).2) := by
    intro M c e hK
    split
    · exact hK
    · exact ProgressEntry.emit_keeps hK _
  unfold applyBackward
  dsimp only
  refine hpost _ _ _ ?_
  split
  · exact moveBack_keeps (ProgressEntry.emit_keeps hM _) hm.index hm.running htarget (fun x hx _ => hx) _ _ _
  · exact moveBack_keeps hM hm.index hm.running htarget (fun x hx _ => hx) _ _ _

/-- **A move back keeps the invariant within a fact**: its refusal adds an effect, and its move moves a running task
back to an earlier step of its line (`applyBackward_keeps`). -/
theorem eventKeeps_backward : EventKeeps step EventBackward := by
  intro e s P hk h _ hid
  rw [step_backward hk] at hid ⊢
  rw [pendAfter_request (Or.inl hk)]
  revert hid
  unfold backward
  cases hj : backwardJudge s e.backward with
  | refused r =>
    intro hid
    exact ProgressReport.invAt_refuse (ProgressEntry.Keeps.start h) hid
  | applied ti target =>
    intro hid
    exact (applyBackward_keeps h (S6Judge.backwardJudge_applied hj)).invAt hid
  | mergeReturn ti =>
    intro hid
    unfold tellMergeReturn at hid ⊢
    dsimp only at hid ⊢
    split at hid ⊢ <;>
      exact (ProgressEntry.emit_keeps (ProgressEntry.emit_keeps (ProgressEntry.Keeps.start h) _) _).invAt hid

/-! ## The retry and the lost worker -/

/-- What `restartOut` reads of a decision that holds a start again, owes an entry, enters a step or holds a start for
the children: the held start's task runs at a step of its line waiting for its agent, its start on the claim its line
gives; the owe is of the entry of a run of the record, of the owe's task, place and role; the task entered runs free at
a step of its line; a hold for the children has open children to wait on. -/
def RestartFits (s : State) : Restart → Prop
  | .rehold ti start _ =>
    ti < s.tasks.length ∧ (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true ∧
      (s.tasks.getD ti default).state = TaskRunning ∧ (s.tasks.getD ti default).wait = WaitAgent ∧
      start.claim = claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at»
  | .reowe o _ => ∃ u ∈ s.runs, u.task = o.task ∧ u.place = o.place ∧ u.role = o.role ∧ u.entry = o.entry
  | .enter ti _ _ =>
    ti < s.tasks.length ∧ (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true ∧
      (s.tasks.getD ti default).state = TaskRunning ∧
      runsFreeAt s.tasks (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» = true
  | .awaitChildren _ _ => s.openChildren ≠ []
  | _ => True

/-- A retry's owe is of the run its step stands on (`entryRun`), which the judge found. -/
theorem retryJudge_run {s : State} {at_ : Core.Time} {r : Retry} {o : Owe} {lost : Option LostWorker}
    (h : retryJudge s at_ r = .reowe o lost) :
    ∃ u ∈ s.runs, u.task = o.task ∧ u.place = o.place ∧ u.role = o.role ∧ u.entry = o.entry := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · split at h <;> simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  rename_i hfound
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hfound
  split at h
  · simp at h
  · simp only [Restart.reowe.injEq] at h
    obtain ⟨rfl, -⟩ := h
    obtain ⟨hm, ht, hp, hr⟩ := (ProgressReport.entryRun_spec _ _ _ _).2 hfound.1
    exact ⟨_, hm, ht, hp, hr, rfl⟩

/-- A lost worker's owe is of the run its step stands on: the judge reads that run's entry as the lost run's, which is
not 0, so it found it. -/
theorem workerLostJudge_run {s : State} {at_ : Core.Time} {w : WorkerLost} {o : Owe} {lost : Option LostWorker}
    (h : workerLostJudge s at_ w = .reowe o lost) :
    ∃ u ∈ s.runs, u.task = o.task ∧ u.place = o.place ∧ u.role = o.role ∧ u.entry = o.entry := by
  unfold workerLostJudge at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  rename_i run _
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  rename_i hc
  split at h
  · exact absurd h (by simp)
  simp only [Restart.reowe.injEq] at h
  obtain ⟨rfl, -⟩ := h
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false, bne_iff_ne, ne_eq,
    Decidable.not_not, beq_iff_eq] at hc
  obtain ⟨⟨⟨⟨⟨h0, he⟩, -⟩, -⟩, -⟩, -⟩ := hc
  obtain ⟨hnf, hf⟩ := ProgressReport.entryRun_spec s.runs run.task run.place w.role
  cases hfd : (entryRun s.runs run.task run.place w.role).2
  · exfalso
    apply h0
    rw [← he, hnf hfd]
    first | rfl | decide | simp
  · obtain ⟨hm, ht, hp, hr⟩ := hf hfd
    exact ⟨_, hm, ht, hp, hr, he⟩

theorem retryJudge_fits (s : State) (at_ : Core.Time) (r : Retry) : RestartFits s (retryJudge s at_ r) := by
  cases h : retryJudge s at_ r with
  | refused => trivial
  | nothing => trivial
  | resend => trivial
  | stopped => trivial
  | rehold ti start since =>
    have R := S6Judge.retryJudge_rehold h
    exact ⟨R.index, R.onLine, R.running, R.waits, R.claim⟩
  | reowe o lost => exact retryJudge_run h
  | enter ti fresh reason =>
    have E := S6Judge.retryJudge_enter h
    exact ⟨E.index, E.onLine, E.running, E.free⟩
  | awaitChildren ti reason =>
    show s.openChildren ≠ []
    intro h0
    have hc := (S6Judge.retryJudge_awaitChildren h).holds
    unfold childrenHold at hc
    simp [h0] at hc

theorem workerLostJudge_fits (s : State) (at_ : Core.Time) (w : WorkerLost) :
    RestartFits s (workerLostJudge s at_ w) := by
  rcases S6Judge.workerLostJudge_shape s at_ w with h | ⟨o, p, h⟩ | ⟨o, p, l, h⟩ <;> rw [h]
  · trivial
  · exact workerLostJudge_run h
  · trivial

/-- A lost worker's point (`keepLost`) writes the lost workers alone, which `Same` does not read, and adds no effect. -/
theorem fr_keepLost (a : Stepping) (l : Option LostWorker) : ProgressEntry.Fr a (keepLost a l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq a l
  rw [hk]
  exact ⟨by same_rfl, ProgressEntry.grows_of_eq rfl rfl⟩

/-- `waitAgent` reads no wait of the task it holds: it writes the task waiting for its agent at its own index, so it
holds the start of a task that waits for its agent as it holds that of the same task waiting for nothing. -/
theorem waitAgent_unwaited (q : Stepping) {i : Nat} {t : Task} (hN : (q.s.tasks.map (·.id)).Nodup)
    (hi : i < q.s.tasks.length) (ht : q.s.tasks.getD i default = t) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    waitAgent q t step start since =
      waitAgent { q with s.tasks := putTask q.s.tasks i { t with wait := "" } } { t with wait := "" } step start
        since := by
  have h1 : taskIndex q.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  have h2 : taskIndex (putTask q.s.tasks i { t with wait := "" }) t.id = (i, true) :=
    ProgressEntry.taskIndex_putTask hN hi (u := { t with wait := "" }) (by rw [ht])
  unfold waitAgent
  simp only [Id.run_pure, mootAgentTask_spec, emit_eq, h1, h2]
  simp only [putTask, List.set_set]

/-- A fresh retry of a task waiting for its agent keeps the invariant: the owes of the task's step withdrawn and its
occupant forgotten, its start is held again as the busy hand-off holds one (`waitAgent_keeps`, of the task waiting for
nothing, `waitAgent_unwaited`); its step is no merge, where it waits for its agent (`Writes.heldStart_phase`). -/
theorem rehold_keeps {P : List (String × Int64)} {s : State} {at_ : Core.Time} {ti : Nat} {start : Owe}
    (h : InvAt P s) (hi : ti < s.tasks.length)
    (hon : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true)
    (hrun : (s.tasks.getD ti default).state = TaskRunning) (hwa : (s.tasks.getD ti default).wait = WaitAgent)
    (hcl : start.claim = claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at») (since : Core.Time) :
    ProgressEntry.Keeps P (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role) Core.EntrySuperseded)
      (s.tasks.getD ti default).id) (s.tasks.getD ti default)
      (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1 start since) := by
  have hN : (s.tasks.map (·.id)).Nodup := (ProgressEntry.invAt_iff.mp h).1.contract.nodup
  have htm : s.tasks.getD ti default ∈ s.tasks := ProgressEntry.getD_mem hi
  have hmer : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase ≠ Merging := by
    obtain ⟨j, hj⟩ := ProgressEntry.Ledger.waits h.2.2.1 _ htm hrun hwa
    exact Writes.heldStart_phase hN htm (ProgressEntry.invAt_iff.mp h).1.contract.noMergeWaits hj
  generalize hT : s.tasks.getD ti default = t at hon hrun hwa hcl htm hmer ⊢
  have h0 : ProgressEntry.Keeps ((t.id, t.«at») :: P) { s, effects := [], «at» := at_ } :=
    (ProgressEntry.Keeps.start h).mono fun x hx => List.mem_cons_of_mem _ hx
  have K1 := ProgressEntry.mootOwed_keeps h0
    (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
    fun o _ hm u _ hu1 hu2 _ => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      left
      rw [hu1, hu2, hm.1.1, hm.1.2]
      exact List.mem_cons_self
  have K2 := ProgressEntry.forgetRunningAgent_keeps K1 t.id
  obtain ⟨hTX, hown, hra, hkn⟩ := ProgressEvents.moot_forget_fields { s, effects := [], «at» := at_ }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded t.id
  have hgone := ProgressEntry.forgetRunningAgent_gone (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded) t.id
    (by rw [hkn]; exact h.1.2.1) (by rw [hra]; exact h.2.2.2.1)
  generalize hX : forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded)
      t.id = X at K2 hTX hown hgone ⊢
  have hiX : ti < X.s.tasks.length := by rw [hTX]; exact hi
  have htX : X.s.tasks.getD ti default = t := by rw [hTX]; exact hT
  have hNX : (X.s.tasks.map (·.id)).Nodup := by rw [hTX]; exact hN
  have htmX : t ∈ X.s.tasks := by rw [hTX]; exact htm
  rw [waitAgent_unwaited X hNX hiX htX]
  have K3 : ProgressEntry.Keeps ((t.id, t.«at») :: P)
      { X with s.tasks := putTask X.s.tasks ti { t with wait := "" } } := by
    refine ProgressEntry.putTask_keeps K2 hiX _ (by rw [htX]) (by rw [htX]) (by rw [htX]) ?_ ?_ ?_
      (fun x hx _ => hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
    · intro hI
      refine ⟨?_, ?_, ?_, ((ProgressEntry.invAt_iff.mp hI).1.noHolds.2.2.2.2.1 t htmX).2.2.2⟩ <;>
        (dsimp only; rw [hrun]; decide)
    · exact ProgressEntry.always_of_ne (by dsimp only; rw [hrun]; decide)
    · intro _ _ _ _
      exact Or.inl ⟨⟨hrun, rfl⟩, hon⟩
  have hclaim : start.claim =
      claimOf { X with s.tasks := putTask X.s.tasks ti { t with wait := "" } }.s { t with wait := "" } t.«at» := by
    rw [hcl]
    simp only [claimOf, hown]
    try exact rfl
  refine ProgressEntry.waitAgent_keeps K3 (by simpa [putTask] using hiX) (ProgressEntry.getD_putTask_self hiX _) hrun
    hon rfl hclaim
    (by dsimp only; decide) (fun _ o ho => hgone o ho) ?_ since hmer
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hx

/-- `restartOut` keeps the invariant where its decision fits the state (`RestartFits`): a refusal, a re-send and the
notice of a stop add an effect (a stop's point is kept in the lost workers, which `Same` does not read), nothing changes
nothing, an owe is of a run of the record, a held start is held again (`rehold_keeps`), and a step entered enters a
task that runs free there, exempt for its entry (`enter_keeps`). A hold for the children waits on open children, which
no state of the invariant has (`NoHolds`). -/
theorem restartOut_keeps {P : List (String × Int64)} {s : State} {at_ : Core.Time} {d : Restart} (h : InvAt P s)
    (hf : RestartFits s d) (hp : IdsPositive (restartOut s at_ d).2) : InvAt P (restartOut s at_ d).1 := by
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := at_ } := ProgressEntry.Keeps.start h
  cases d with
  | refused status code words => exact ProgressReport.invAt_refuse h0 hp
  | nothing => exact h
  | resend o => exact (ProgressEntry.emit_keeps h0 _).invAt hp
  | reowe o lost =>
    obtain ⟨u, hu, ht, hpl, hr, he⟩ := hf
    obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := at_ } lost
    have hK := h0.fr (fr_keepLost { s, effects := [], «at» := at_ } lost)
    rw [hk] at hK
    rw [S6Judge.restartOut_reowe_eq, hk] at hp ⊢
    refine (ProgressEntry.owe_keeps hK _ o ?_ ?_).invAt hp
    · rw [← he, ← hr]
      exact ProgressReport.int64_le_max_left (ProgressReport.le_highestEntry hu _ rfl)
    · intro x hx h1 h2 h3 h4
      rw [← hpl]
      exact ProgressReport.runsApart_of h x hx u hu (h1.trans ht.symm) (h2.trans hr.symm) (h3.trans he.symm) h4
  | rehold ti start since =>
    obtain ⟨hi, hon, hrun, hwa, hcl⟩ := hf
    exact (rehold_keeps h hi hon hrun hwa hcl since).invAt hp
  | enter ti fresh reason =>
    obtain ⟨hi, hon, hrun, hfree⟩ := hf
    have hN : (s.tasks.map (·.id)).Nodup := (ProgressEntry.invAt_iff.mp h).1.contract.nodup
    have hw : (s.tasks.getD ti default).wait = "" := by
      unfold runsFreeAt at hfree
      rw [C5Frames.taskIndex_nodup hN hi] at hfree
      simp only [Bool.and_eq_true, beq_iff_eq] at hfree
      exact hfree.1.2
    have hK : ProgressEntry.Keeps (((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») :: P)
        { s, effects := [], «at» := at_ } := h0.mono fun x hx => List.mem_cons_of_mem _ hx
    rw [S6Judge.restartOut_enter_eq] at hp ⊢
    refine (ProgressEntry.enter_keeps hK hi rfl hrun hw hon List.mem_cons_self ?_ false default reason default
      fresh).invAt hp
    intro x hx hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hx
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq] at hp ⊢
    exact (ProgressEntry.emit_keeps (h0.fr (fr_keepLost _ (some lost))) _).invAt hp
  | awaitChildren ti reason => exact absurd (ProgressEntry.invAt_iff.mp h).1.noHolds.2.2.2.1 hf

/-- **A retry keeps the invariant within a fact** (`restartOut_keeps`, `retryJudge_fits`). -/
theorem eventKeeps_retry : EventKeeps step EventRetry := by
  intro e s P hk h _ hid
  rw [step_retry hk] at hid ⊢
  rw [pendAfter_request (Or.inr (Or.inl hk))]
  exact restartOut_keeps h (retryJudge_fits s e.«at» e.retry) hid

/-- **A lost worker keeps the invariant within a fact** (`restartOut_keeps`, `workerLostJudge_fits`). -/
theorem eventKeeps_workerLost : EventKeeps step EventWorkerLost := by
  intro e s P hk h _ hid
  rw [step_workerLost hk] at hid ⊢
  rw [pendAfter_request (Or.inr (Or.inr hk))]
  exact restartOut_keeps h (workerLostJudge_fits s e.«at» e.workerLost) hid

end Workflow.ProgressRequests

/-- info: 'Workflow.ProgressRequests.moveBack_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressRequests.moveBack_keeps
/-- info: 'Workflow.ProgressRequests.waitAgent_unwaited' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressRequests.waitAgent_unwaited
/-- info: 'Workflow.ProgressRequests.restartOut_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressRequests.restartOut_keeps
/-- info: 'Workflow.ProgressRequests.eventKeeps_backward' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressRequests.eventKeeps_backward
/-- info: 'Workflow.ProgressRequests.eventKeeps_retry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressRequests.eventKeeps_retry
/--
info: 'Workflow.ProgressRequests.eventKeeps_workerLost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.ProgressRequests.eventKeeps_workerLost
