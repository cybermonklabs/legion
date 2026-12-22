import Cores.Workflow.MergedNeverBackReport

/-!
# Over every step and every run: work on main is never sent back

`step_merged_never_back`: every event of the copy's `step`, from every state whose tasks meet the rows' contract,
sends back no task whose work is on main (`onMain`: its own pull request merged to main, or a person merged its passed
head outside it) (`NoneSentBack`, through the walk `MergedNeverBackWalk.lean` from each event's input,
`MergedNeverBackReport.lean`), but by the settle's rejoin of one that implements nothing, which runs its attesting step
again and keeps its merged work (LEGION 2026-12-18 20:16Z); and it refuses a current failure that names only such tasks
(`MergedFailureRefused`). `run_merged_never_back`: no task on main at the start of a run of events is sent back at its
end, as `NotSentBack` reads it, but by such rejoins (`RunNotBack`). `step_flag_at_loaded_head` and
`run_flag_at_loaded_head`: the loader's ancestry fact holds after a step, or at the end of a run, only of a task that
held it at the start, at the same passed head (`FlagAtLoadedHead`), the head the loader computed it at (WF-OM1); a
rejoin keeps both.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

theorem rejoined_eq (T : Task) : SettleAttest.Rejoined T = rejoinedTask T := rfl

/-- The reference of a walk keeps each task's core. -/
theorem RejoinRef.core_at {a r : List Task} (h : RejoinRef a r) (i : Nat) :
    core (r.getD i default) = core (a.getD i default) := by
  rcases h.2 i with e | ⟨-, e⟩ <;> rw [e]; rfl

theorem RejoinRef.cores {a r : List Task} (h : RejoinRef a r) : r.map core = a.map core := by
  refine List.ext_getElem (by simp [h.1]) fun i h1 h2 => ?_
  have hi : i < r.length := by simpa using h1
  have hi' : i < a.length := by simpa using h2
  have := h.core_at i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hi',
    Option.getD_some] at this
  simpa using this

/-- Every task of the input, on main or not, is not sent back as `NotSentBack` reads it, or implements nothing and is
not sent back from its rejoin; `NotSentBack`'s last condition is empty for a task whose work is off main in the output. -/
theorem notBack_all {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    NotSentBack (s.tasks.getD j default) (out.1.tasks.getD j default) ∨
      RejoinedNotBack (s.tasks.getD j default) (out.1.tasks.getD j default) := by
  obtain ⟨x, r, hx, hR, hk⟩ := h
  rw [hx]
  obtain ⟨⟨hc, hps, hpm, hf, hfall⟩, hb⟩ := hk.task j
  simp only at hc hps hpm hf hfall hb
  rcases hR.2 j with e | ⟨hi, e⟩
  · rw [e] at hc hps hpm hf hfall hb
    exact Or.inl ⟨(core_eq hc).1, hps, hpm, hf, hfall, hb⟩
  · rw [e] at hc hps hpm hf hfall hb
    exact Or.inr ⟨hi, (core_eq hc).1, hps, hpm, hf, hfall, hb⟩

theorem noneSentBack_of {s : State} {out : State × List Effect} (h : MOut s out) : NoneSentBack s out :=
  fun j _ _ => notBack_all h j

/-- What a hand-off reads of the task it starts: it stands in the list and runs. -/
theorem await_facts {s : State} {t : Core.Time} {ti : Nat} (hN : (s.tasks.map (·.id)).Nodup)
    (hti : ti < s.tasks.length) (hrun : (s.tasks.getD ti default).state = TaskRunning) :
    StartOK { s, effects := [], «at» := t } (s.tasks.getD ti default) :=
  StartOK.fresh_at (KeepsMerged.refl _ hN) hti (TaskOK.low_of (TaskOK.refl _ ti) (stepsPassed_running hrun))

theorem found_of_not {l : List Task} {id : String} (h : ¬(!(taskIndex l id).snd) = true) :
    (taskIndex l id).1 < l.length :=
  (C5Frames.taskIndex_found (by simpa using h)).1

theorem running_of_guard {a b d e f : Bool} {T : Task}
    (h : ¬(a || b || (T.state != TaskRunning) || d || e || f) = true) : T.state = TaskRunning := by
  simp only [Bool.or_eq_true, not_or, bne_iff_ne, ne_eq, Decidable.not_not] at h
  exact h.1.1.1.2

/-- A loop that hands back nothing, or the input state with no effect, then a continuation the walk holds of. -/
theorem mout_after_loop {s : State} {β : Type}
    (F : Id (Option (State × List Effect) × β)) (k : Option (State × List Effect) × β → Id (State × List Effect))
    (hF : (Id.run F).1 = none ∨ (Id.run F).1 = some (s, []))
    (hk : ∀ x : Option (State × List Effect) × β, x.1 = none → MOut s (Id.run (k x)))
    (hs : ∀ x : Option (State × List Effect) × β, x.1 = some (s, []) → MOut s (Id.run (k x))) :
    MOut s (Id.run (F >>= k)) := by
  rcases hF with h | h
  · exact hk _ h
  · exact hs _ h

/-- The loop of a hand-off over the agent's waits: it hands back nothing, or the input state with no effect. -/
theorem await_loop (s : State) (init : Core.Time)
    (f : AgentWaiter → Option (State × List Effect) × Core.Time →
      Id (ForInStep (Option (State × List Effect) × Core.Time)))
    (hf : ∀ w b, (Id.run (f w b)).value.1 = none ∨ (Id.run (f w b)).value.1 = some (s, [])) :
    (Id.run (forIn s.agentWaiters (none, init) f)).1 = none ∨
      (Id.run (forIn s.agentWaiters (none, init) f)).1 = some (s, []) :=
  forIn_inv (fun x : Option (State × List Effect) × Core.Time => x.1 = none ∨ x.1 = some (s, [])) (Or.inl rfl)
    fun w _ b _ => hf w b

set_option maxHeartbeats 1000000 in
/-- A start handed to the core: it is owed at once, or it waits for its agent; both start a task that runs. -/
theorem mout_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s (awaitAgent s t start) := by
  unfold awaitAgent
  simp only [Id.run_pure, Id.run_bind]
  repeat' split
  all_goals first
    | exact mout_same hN []
    | (apply mout_after_loop
       · apply await_loop
         intro w b
         repeat' split
         all_goals first | exact Or.inl rfl | exact Or.inr rfl
       · rintro ⟨o, b⟩ h
         dsimp only at h
         subst h
         dsimp only [Id.run_pure]
         first
           | exact mout_same hN []
           | exact mout_keeps (KeepsMerged.enterReady (KeepsMerged.refl _ hN)
               (await_facts hN (found_of_not ‹_›) (running_of_guard ‹_›)))
           | exact mout_keeps (KeepsMerged.waitAgent
               (KeepsMerged.forgetRunningAgent (KeepsMerged.mootOwed (KeepsMerged.refl _ hN)))
               (await_facts hN (found_of_not ‹_›) (running_of_guard ‹_›)))
       · rintro ⟨o, b⟩ h
         dsimp only at h
         subst h
         dsimp only [Id.run_pure]
         exact mout_same hN [])

/-- A move back of the task at `ti`, which stands in the list and whose work is off main: written at an earlier place,
its wait cleared and its count raised, then entered there. Off main, `NotSentBack` asks nothing of its place or count. -/
theorem KeepsMerged.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hoff : onMain (x.s.tasks.getD ti default) = false) : KeepsMerged a (moveBack x ti target reason n w) := by
  have hT0 := KeepsMerged.fresh_at h hti
  have hT : TaskOK a.s ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskOK.unmerged (h.task ti) hoff rfl rfl rfl
  have hP : KeepsMerged a { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } } :=
    KeepsMerged.put h rfl hT
  have hE : StartOK a { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    ⟨TaskOK.unmerged hT0 hoff rfl rfl rfl, TaskOK.low_of_off hT0 hoff⟩
  unfold Workflow.moveBack
  exact KeepsMerged.emit (KeepsMerged.enter hP hE)

/-- A move back sends back no task on main: its refusal writes none, and it moves only a task whose work is off main
(`onMain`, `S6Judge.Moves.notOnMain`). -/
theorem mout_backward (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s (backward s t b) := by
  have hk : KeepsMerged { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMerged.refl _ hN
  unfold backward
  split
  · exact mout_refuse hk
  · rename_i ti target hj
    have hM := S6Judge.backwardJudge_applied hj
    refine mout_keeps (t := t) ?_
    unfold applyBackward
    dsimp only
    refine km_ite ?_ (KeepsMerged.emit ?_) <;> refine KeepsMerged.moveBack ?_ ?_ ?_ <;> split
    all_goals first
      | exact KeepsMerged.emit (KeepsMerged.mk hk rfl)
      | exact KeepsMerged.mk hk rfl
      | (rw [emit_eq]; exact hM.index)
      | exact hM.index
      | (rw [emit_eq]; exact hM.notOnMain)
      | exact hM.notOnMain

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsMerged.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsMerged a x) :
    KeepsMerged a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsMerged.mk h rfl

/-- What a retry's or a lost worker's decision does sends back no task: a start held again sets only its task's wait
for its agent, a start held for the children writes the state of a running task, a step entered enters a running task
as a hand-off's start does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem mout_restartOut (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since →
      ti < s.tasks.length ∧ (s.tasks.getD ti default).state = TaskRunning)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason →
      ti < s.tasks.length ∧ (s.tasks.getD ti default).state = TaskRunning)
    (hac : ∀ ti reason, j = .awaitChildren ti reason → (s.tasks.getD ti default).state = TaskRunning) :
    MOut s (restartOut s t j) := by
  have hk : KeepsMerged { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMerged.refl _ hN
  cases j with
  | refused status code words => exact mout_refuse hk
  | nothing => exact mout_same hN []
  | rehold ti start since =>
    obtain ⟨hti, hrun⟩ := hrh ti start since rfl
    exact mout_keeps (KeepsMerged.waitAgent (KeepsMerged.forgetRunningAgent (KeepsMerged.mootOwed hk))
      (await_facts hN hti hrun))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact mout_keeps (KeepsMerged.owe (KeepsMerged.keepLost hk))
  | resend o => exact mout_keeps (KeepsMerged.emit hk)
  | enter ti fresh reason =>
    obtain ⟨hti, hrun⟩ := hen ti fresh reason rfl
    rw [S6Judge.restartOut_enter_eq]
    exact mout_keeps (KeepsMerged.enter hk (await_facts hN hti hrun))
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact mout_keeps (KeepsMerged.emit (KeepsMerged.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact mout_keeps (KeepsMerged.awaitChildren hk (TaskOK.refl _ ti)
      (TaskOK.low_of (TaskOK.refl _ ti) (stepsPassed_running (hac ti reason rfl))))

theorem mout_step (s : State) (e : Event) (hc : Rows.Contract s) : MOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact mout_report s e.«at» e.report hc
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact mout_delivered s e.effect hc.1
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact mout_pullRequestEvent s e.«at» e.pullRequest hc
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact mout_agentAvailable s e.«at» e.agentGeneration none hc.1
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact mout_awaitAgent s e.«at» e.agentStart hc.1
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    exact mout_settle s e.«at» hc
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    exact mout_settleStart s e.«at» e.starting hc.1
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact mout_agentAvailable s e.«at» s.generation (some e.point) hc.1
  by_cases h10 : (e.kind == EventSignOff) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact mout_signOff s e.«at» e.signOffTask e.signOffCommit hc
  by_cases h11 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact mout_backward s e.«at» e.backward hc.1
  by_cases h12 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact mout_restartOut s e.«at» (retryJudge s e.«at» e.retry) hc.1
      (fun _ _ _ hj => ⟨(S6Judge.retryJudge_rehold hj).index, (S6Judge.retryJudge_rehold hj).running⟩)
      (fun _ _ _ hj => ⟨(S6Judge.retryJudge_enter hj).index, (S6Judge.retryJudge_enter hj).running⟩)
      (fun _ _ hj => (S6Judge.retryJudge_awaitChildren hj).running)
  by_cases h13 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact mout_restartOut s e.«at» (workerLostJudge s e.«at» e.workerLost) hc.1
      (fun _ _ _ hj => absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
      (fun _ _ hj => by
        rcases S6Judge.workerLostJudge_shape s e.«at» e.workerLost with h' | ⟨o, p, h'⟩ | ⟨o, p, l, h'⟩ <;>
          rw [h'] at hj <;> exact absurd hj (by simp))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact mout_same hc.1 []

theorem refused_of_step (s : State) (e : Event) : MergedFailureRefused s e (step s e) := by
  intro hk hJ hC hl hn hall
  have he : step s e = report s e.«at» e.report := by
    unfold step
    simp only [hk, beq_self_eq_true, ↓reduceIte]
  rw [he]
  exact report_refuses_main hJ hC hl hn hall

/-- A step keeps the task count, and each task's id and line, so the rows' contract. -/
theorem step_keeps_contract {s : State} {e : Event} (hc : Rows.Contract s) :
    (step s e).1.tasks.length = s.tasks.length ∧ Rows.Contract (step s e).1 := by
  obtain ⟨x, r, hx, hR, hk⟩ := mout_step s e hc
  rw [hx]
  have hcore : x.s.tasks.map core = s.tasks.map core := hk.cores.trans hR.cores
  have hline : ∀ u ∈ x.s.tasks, ∃ v ∈ s.tasks, v.line = u.line := by
    intro u hu
    have hm : core u ∈ s.tasks.map core := by rw [← hcore]; exact List.mem_map_of_mem hu
    obtain ⟨v, hv, he⟩ := List.mem_map.1 hm
    exact ⟨v, hv, (core_eq he).2.2⟩
  refine ⟨hk.2.1.trans hR.1, by rw [ids_of_core hcore]; exact hc.1, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨v, hv, hl⟩ := hline u hu
    show ∀ step ∈ u.line, _
    rw [← hl]
    exact hc.2.1 v hv
  · obtain ⟨v, hv, hl⟩ := hline u hu
    rw [← hl]
    exact hc.2.2 v hv

/-- A task on main in the output of a step that does not send it back was on main in its input: its own pull request's
merge is kept, and the ancestry fact holds only where it held before. -/
theorem onMain_of_notSentBack {A B : Task} (h : NotSentBack A B) (hm : onMain B = true) : onMain A = true := by
  obtain ⟨-, hps, hpm, hf, -, -⟩ := h
  unfold onMain onMainByOwnPullRequest at hm ⊢
  rw [hps, hpm] at hm
  simp only [Bool.or_eq_true] at hm ⊢
  rcases hm with hm | hm
  · exact Or.inl hm
  · exact Or.inr (hf hm).1

theorem notSentBack_trans {A B C : Task} (h1 : NotSentBack A B) (h2 : NotSentBack B C) : NotSentBack A C := by
  obtain ⟨a1, a2, a3, a4, a5, a6⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6⟩ := h2
  refine ⟨b1.trans a1, b2.trans a2, b3.trans a3, fun h => ?_, fun hA hC => ?_, fun hm => ?_⟩
  · obtain ⟨hB, e2⟩ := b4 h
    obtain ⟨hA, e1⟩ := a4 hB
    exact ⟨hA, e2.trans e1⟩
  · cases hB : B.passedHeadOnMain
    · exact a5 hA hB
    · have hmB : onMain B = true := by unfold onMain; rw [hB]; simp
      cases hp : stepsPassed A
      · rfl
      · have := (a6 hmB).2.2.1 hp
        rw [b5 hB hC] at this
        exact absurd this (by decide)
  · have hmB := onMain_of_notSentBack ⟨b1, b2, b3, b4, b5, b6⟩ hm
    obtain ⟨c1, c2, c3, c4, c5⟩ := a6 hmB
    obtain ⟨d1, d2, d3, d4, d5⟩ := b6 hm
    exact ⟨d1.trans c1, Int64.le_trans c2 d2, fun h => d3 (c3 h), fun h => d4 (c4 h), fun h => d5 (c5 h)⟩

theorem notSentBack_refl (A : Task) : NotSentBack A A :=
  ⟨rfl, rfl, rfl, fun h => ⟨h, rfl⟩, fun h1 h2 => absurd h1 (by rw [h2]; decide),
    fun _ => ⟨rfl, Int64.le_refl _, id, id, id⟩⟩

/-- A step keeps each task's line. -/
theorem mout_line {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    (out.1.tasks.getD j default).line = (s.tasks.getD j default).line := by
  obtain ⟨x, r, hx, hR, hk⟩ := h
  rw [hx]
  exact (core_eq ((hk.task j).1.1.trans (hR.core_at j))).2.2

theorem line_rejoinedN (k : Nat) (T : Task) : (rejoinedN k T).line = T.line := by
  induction k with
  | zero => rfl
  | succ k ih => exact ih

/-- A rejoin keeps the ancestry fact, the passed head and the own pull request's merge. -/
theorem fields_rejoinedN (k : Nat) (T : Task) :
    (rejoinedN k T).passedHeadOnMain = T.passedHeadOnMain ∧ (rejoinedN k T).passedHead = T.passedHead ∧
      (rejoinedN k T).pullState = T.pullState ∧
      (rejoinedN k T).pullMergedIntoIssueBase = T.pullMergedIntoIssueBase := by
  induction k with
  | zero => exact ⟨rfl, rfl, rfl, rfl⟩
  | succ k ih => exact ih

theorem rejoinedN_succ' (k : Nat) (T : Task) : rejoinedN k (rejoinedTask T) = rejoinedN (k + 1) T := by
  induction k with
  | zero => rfl
  | succ k ih => show rejoinedTask (rejoinedN k (rejoinedTask T)) = rejoinedTask (rejoinedN (k + 1) T); rw [ih]

/-- A task not sent back from another of its line is not sent back from it when both are rejoined. -/
theorem notSentBack_rejoined {A B : Task} (h : NotSentBack A B) (hl : B.line = A.line) :
    NotSentBack (rejoinedTask A) (rejoinedTask B) := by
  obtain ⟨a1, a2, a3, a4, -, a6⟩ := h
  refine ⟨a1, a2, a3, a4, fun _ _ => ?_, fun hm => ⟨?_, ?_, ?_, ?_, ?_⟩⟩
  · unfold stepsPassed rejoinedTask; simp; decide
  · show B.pass + 1 = A.pass + 1
    rw [((a6 hm).1)]
  · show firstAttesting A ≤ firstAttesting B
    rw [MergedNeverBack.firstAttesting_of_line hl]
    exact Int64.le_refl _
  · intro h; exact absurd h (by unfold stepsPassed rejoinedTask; simp; decide)
  · intro h; exact absurd h (by unfold isDone rejoinedTask; simp; decide)
  · intro h; exact absurd h (by simp [rejoinedTask]; decide)

theorem notSentBack_rejoinedN {A B : Task} (h : NotSentBack A B) (hl : B.line = A.line) :
    ∀ k, NotSentBack (rejoinedN k A) (rejoinedN k B)
  | 0 => h
  | k + 1 => notSentBack_rejoined (notSentBack_rejoinedN h hl k)
      (by rw [line_rejoinedN, line_rejoinedN]; exact hl)

/-- A step's relation of a task, then a run's. -/
theorem runNotBack_cons {T T1 T2 : Task} (h1 : NotSentBack T T1 ∨ RejoinedNotBack T T1) (hl : T1.line = T.line)
    (h2 : RunNotBack T1 T2) : RunNotBack T T2 := by
  obtain ⟨k, hk, n2⟩ := h2
  have hi1 : k = 0 ∨ implements T1 = false → k = 0 ∨ implements T = false := by
    rintro (h | h)
    · exact Or.inl h
    · exact Or.inr (by rw [← MergedNeverBack.implements_of_line hl]; exact h)
  rcases h1 with n1 | ⟨hi, n1⟩
  · exact ⟨k, hi1 hk, notSentBack_trans (notSentBack_rejoinedN n1 hl k) n2⟩
  · refine ⟨k + 1, Or.inr hi, ?_⟩
    have hl' : T1.line = (rejoinedTask T).line := hl
    rw [← rejoinedN_succ']
    exact notSentBack_trans (notSentBack_rejoinedN n1 hl' k) n2

/-- Every task of a run's first state is not sent back at its end, as `NotSentBack` reads it, but by the rejoins of a
task that implements nothing. -/
theorem run_notBack_all (s : State) (es : List Event) (hc : Rows.Contract s) (j : Nat) :
    RunNotBack (s.tasks.getD j default) ((runOf step s es).tasks.getD j default) := by
  induction es generalizing s with
  | nil => exact ⟨0, Or.inl rfl, notSentBack_refl _⟩
  | cons e es ih =>
    obtain ⟨-, hc'⟩ := step_keeps_contract (e := e) hc
    have hr : runOf step s (e :: es) = runOf step (step s e).1 es := rfl
    rw [hr]
    exact runNotBack_cons (notBack_all (mout_step s e hc) j) (mout_line (mout_step s e hc) j) (ih (step s e).1 hc')

/-- A task on main whose own pull request merged, or that is passed, is on main after any step that does not send it
back: only a task on main by its ancestry fact alone that is not passed can leave main, so for every other task on
main `NotSentBack`'s last condition always binds. -/
theorem notSentBack_stays {T T' : Task} (h : NotSentBack T T') (hm : onMain T = true)
    (ho : onMainByOwnPullRequest T = true ∨ stepsPassed T = true) : onMain T' = true := by
  obtain ⟨-, hps, hpm, -, hfall, -⟩ := h
  have hown : onMainByOwnPullRequest T' = onMainByOwnPullRequest T := by
    unfold onMainByOwnPullRequest; rw [hps, hpm]
  cases hT' : T'.passedHeadOnMain
  · rcases ho with ho | ho
    · unfold onMain; rw [hown, ho]; rfl
    · cases hO : onMainByOwnPullRequest T
      · have hf : T.passedHeadOnMain = true := by
          unfold onMain at hm; rw [hO] at hm; simpa using hm
        rw [hfall hf hT'] at ho; exact absurd ho (by decide)
      · unfold onMain; rw [hown, hO]; rfl
  · unfold onMain; rw [hT']; simp

end MergedNeverBack

/-- Work on main is never sent back, over every event of the copy's `step`, but by the settle's rejoin of a task that
implements nothing (LEGION 2026-12-18 20:16Z). -/
theorem step_merged_never_back : StepMergedNeverBack step := fun s e hc =>
  ⟨noneSentBack_of (mout_step s e hc), refused_of_step s e⟩

/-- Work on main is never sent back, over every run of events of the copy's `step`, but by the rejoins of a task that
implements nothing. -/
theorem run_merged_never_back : RunMergedNeverBack step :=
  fun s es hc j _ _ => run_notBack_all s es hc j

/-- The ancestry fact follows the passed head it was read at, over every event of the copy's `step`. -/
theorem step_flag_at_loaded_head : ∀ s e, Rows.Contract s → FlagAtLoadedHead s (step s e).1 := by
  intro s e hc j h
  rcases notBack_all (mout_step s e hc) j with n | ⟨-, n⟩
  · exact n.2.2.2.1 h
  · exact n.2.2.2.1 h

/-- The ancestry fact follows the passed head it was read at, over every run of events of the copy's `step`: at the
end of a run it holds only of a task that held it at the start, at the same passed head. -/
theorem run_flag_at_loaded_head : ∀ s es, Rows.Contract s → FlagAtLoadedHead s (runOf step s es) := by
  intro s es hc j h
  obtain ⟨k, -, n⟩ := run_notBack_all s es hc j
  obtain ⟨hf, hh, -, -⟩ := fields_rejoinedN k (s.tasks.getD j default)
  obtain ⟨h1, h2⟩ := n.2.2.2.1 h
  exact ⟨hf ▸ h1, h2.trans hh⟩

/-- Over every run of events of the copy's `step`: a task on main at the start whose own pull request merged, or that
is passed, is, but by the rejoins of a task that implements nothing (`k` of them, none where it implements anything),
on main at the end, with no return counted but the rejoins, no place earlier than its last rejoin's, and its pass and
done state kept, where its own pull request merged or it is passed after those rejoins. For `k = 0` this is the
statement before the decision of 2026-12-18 20:16Z: `run_merged_never_back` as it read before the ancestry fact
followed the head, for every task but one on main by that fact alone and not passed, whose fact falls where it passes
again at a new head. -/
theorem run_merged_stays : ∀ s es, Rows.Contract s → ∀ j, onMain (s.tasks.getD j default) = true →
    ∃ k, (k = 0 ∨ implements (s.tasks.getD j default) = false) ∧
      ((onMainByOwnPullRequest (s.tasks.getD j default) = true ∨
          stepsPassed (rejoinedN k (s.tasks.getD j default)) = true) →
        onMain ((runOf step s es).tasks.getD j default) = true ∧
        ((runOf step s es).tasks.getD j default).pass = (rejoinedN k (s.tasks.getD j default)).pass ∧
        (rejoinedN k (s.tasks.getD j default)).«at» ≤ ((runOf step s es).tasks.getD j default).«at» ∧
        (stepsPassed (rejoinedN k (s.tasks.getD j default)) = true →
          stepsPassed ((runOf step s es).tasks.getD j default) = true) ∧
        (isDone (rejoinedN k (s.tasks.getD j default)) = true →
          isDone ((runOf step s es).tasks.getD j default) = true) ∧
        ((rejoinedN k (s.tasks.getD j default)).state = TaskDone →
          ((runOf step s es).tasks.getD j default).state = TaskDone)) := by
  intro s es hc j hm
  obtain ⟨k, hk, h⟩ := run_notBack_all s es hc j
  refine ⟨k, hk, fun ho => ?_⟩
  obtain ⟨hf, -, hps, hpm⟩ := fields_rejoinedN k (s.tasks.getD j default)
  have hown : onMainByOwnPullRequest (rejoinedN k (s.tasks.getD j default)) =
      onMainByOwnPullRequest (s.tasks.getD j default) := by
    unfold onMainByOwnPullRequest; rw [hps, hpm]
  have hm' : onMain (rejoinedN k (s.tasks.getD j default)) = true := by
    unfold onMain; rw [hown, hf]; exact hm
  have hs := notSentBack_stays h hm' (by rw [hown]; exact ho)
  exact ⟨hs, h.2.2.2.2.2 hs⟩

/-- info: 'Workflow.step_merged_never_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_merged_never_back
/-- info: 'Workflow.run_merged_never_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_merged_never_back
/-- info: 'Workflow.step_flag_at_loaded_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_flag_at_loaded_head
/-- info: 'Workflow.run_flag_at_loaded_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_flag_at_loaded_head
/-- info: 'Workflow.run_merged_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_merged_stays

end Workflow
