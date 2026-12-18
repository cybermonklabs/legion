import Cores.Workflow.MergedNeverBackReport

/-!
# Over every step and every run: work on main is never sent back

`step_merged_never_back`: every event of the copy's `step`, from every state whose tasks meet the rows' contract,
sends back no task whose work is on main (`onMain`: its own pull request merged to main, or a person merged its passed
head outside it) (`NoneSentBack`, through the walk `MergedNeverBackWalk.lean` from each event's input,
`MergedNeverBackReport.lean`), but by the settle's rejoin of one that implements nothing, which runs its attesting step
again and keeps its merged work (LEGION 2026-12-18 20:16Z); and it refuses a current failure that names only such tasks
(`MergedFailureRefused`). `run_merged_never_back`: no task on main at the start of a run of events is sent back at its
end, but by such rejoins (`RunNotBack`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

theorem rejoined_eq (T : Task) : SettleAttest.Rejoined T = rejoinedTask T := rfl

/-- The reference of a walk keeps each task's shape. -/
theorem RejoinRef.shape_at {a r : List Task} (h : RejoinRef a r) (i : Nat) :
    shape (r.getD i default) = shape (a.getD i default) := by
  rcases h.2 i with e | ⟨-, -, e⟩ <;> rw [e]; rfl

theorem RejoinRef.shapes {a r : List Task} (h : RejoinRef a r) : r.map shape = a.map shape := by
  refine List.ext_getElem (by simp [h.1]) fun i h1 h2 => ?_
  have hi : i < r.length := by simpa using h1
  have hi' : i < a.length := by simpa using h2
  have := h.shape_at i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hi',
    Option.getD_some] at this
  simpa using this

theorem noneSentBack_of {s : State} {out : State × List Effect} (h : MOut s out) : NoneSentBack s out := by
  obtain ⟨x, r, hx, hR, hk⟩ := h
  intro j _ hm
  rw [hx]
  have hT := hk.task j
  unfold TaskOK at hT
  simp only at hT
  rcases hR.2 j with e | ⟨-, hi, e⟩
  · rw [e] at hT
    obtain ⟨⟨hsh, hps, hpm⟩, hb⟩ := hT
    obtain ⟨b1, b2, b3, b4, b5⟩ := hb hm
    exact Or.inl ⟨(shape_eq hsh).1, hps, hpm, shape_onMainFact hsh, b1, b2, b3, b4, b5⟩
  · rw [e] at hT
    obtain ⟨⟨hsh, hps, hpm⟩, hb⟩ := hT
    obtain ⟨b1, b2, b3, b4, b5⟩ := hb hm
    exact Or.inr ⟨hi, (shape_eq hsh).1, hps, hpm, shape_onMainFact hsh, b1, b2, b3, b4, b5⟩

/-- A step keeps each task's line. -/
theorem mout_line {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    (out.1.tasks.getD j default).line = (s.tasks.getD j default).line := by
  obtain ⟨x, r, hx, hR, hk⟩ := h
  rw [hx]
  exact (shape_eq ((hk.task j).1.1.trans (hR.shape_at j))).2.2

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

theorem mout_step (s : State) (e : Event) (hc : Rows.Contract s) : MOut s (step s e) := by
  unfold step
  split
  · exact mout_report s e.«at» e.report hc
  split
  · exact mout_delivered s e.effect hc.1
  split
  · exact mout_pullRequestEvent s e.«at» e.pullRequest hc
  split
  · exact mout_agentAvailable s e.«at» e.agentGeneration none hc.1
  split
  · exact mout_awaitAgent s e.«at» e.agentStart hc.1
  split
  · exact mout_settle s e.«at» hc
  split
  · exact mout_settleStart s e.«at» e.starting hc.1
  split
  · exact mout_agentAvailable s e.«at» s.generation (some e.point) hc.1
  · exact mout_same hc.1 []

theorem refused_of_step (s : State) (e : Event) : MergedFailureRefused s e (step s e) := by
  intro hk hJ hC hn hall
  have he : step s e = report s e.«at» e.report := by
    unfold step
    simp only [hk, beq_self_eq_true, ↓reduceIte]
  rw [he]
  exact report_refuses_main hJ hC hn hall

/-- A step keeps the task count, and each task's id and line, so the rows' contract. -/
theorem step_keeps_contract {s : State} {e : Event} (hc : Rows.Contract s) :
    (step s e).1.tasks.length = s.tasks.length ∧ Rows.Contract (step s e).1 := by
  obtain ⟨x, r, hx, hR, hk⟩ := mout_step s e hc
  rw [hx]
  have hsh : x.s.tasks.map shape = s.tasks.map shape := hk.shapes.trans hR.shapes
  have hline : ∀ u ∈ x.s.tasks, ∃ v ∈ s.tasks, v.line = u.line := by
    intro u hu
    have hm : shape u ∈ s.tasks.map shape := by rw [← hsh]; exact List.mem_map_of_mem hu
    obtain ⟨v, hv, he⟩ := List.mem_map.1 hm
    exact ⟨v, hv, (shape_eq he).2.2⟩
  refine ⟨hk.2.1.trans hR.1, by rw [ids_of_shape hsh]; exact hc.1, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨v, hv, hl⟩ := hline u hu
    show ∀ step ∈ u.line, _
    rw [← hl]
    exact hc.2.1 v hv
  · obtain ⟨v, hv, hl⟩ := hline u hu
    rw [← hl]
    exact hc.2.2 v hv

theorem notSentBack_trans {A B C : Task} (h1 : NotSentBack A B) (h2 : NotSentBack B C) : NotSentBack A C := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, Int64.le_trans a6 b6, fun h => b7 (a7 h),
    fun h => b8 (a8 h), fun h => b9 (a9 h)⟩

theorem onMain_of_notSentBack {A B : Task} (h : NotSentBack A B) : onMain B = onMain A := by
  unfold onMain onMainByOwnPullRequest; rw [h.2.1, h.2.2.1, h.2.2.2.1]

theorem notSentBack_refl (A : Task) : NotSentBack A A :=
  ⟨rfl, rfl, rfl, rfl, rfl, Int64.le_refl _, id, id, id⟩

theorem line_rejoinedN (k : Nat) (T : Task) : (rejoinedN k T).line = T.line := by
  induction k with
  | zero => rfl
  | succ k ih => exact ih

theorem rejoinedN_succ' (k : Nat) (T : Task) : rejoinedN k (rejoinedTask T) = rejoinedN (k + 1) T := by
  induction k with
  | zero => rfl
  | succ k ih => show rejoinedTask (rejoinedN k (rejoinedTask T)) = rejoinedTask (rejoinedN (k + 1) T); rw [ih]

/-- A task not sent back from another of its line is not sent back from it when both are rejoined. -/
theorem notSentBack_rejoined {A B : Task} (h : NotSentBack A B) (hl : B.line = A.line) :
    NotSentBack (rejoinedTask A) (rejoinedTask B) := by
  obtain ⟨a1, a2, a3, a4, a5, -, -, -, -⟩ := h
  refine ⟨a1, a2, a3, a4, by show B.pass + 1 = A.pass + 1; rw [a5], ?_, ?_, ?_, ?_⟩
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

/-- A step's relation of a task on main, then a run's. -/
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

theorem onMain_of_step {A B : Task} (h : NotSentBack A B ∨ RejoinedNotBack A B) : onMain B = onMain A := by
  rcases h with h | ⟨-, h⟩
  · exact onMain_of_notSentBack h
  · exact (onMain_of_notSentBack h : onMain B = onMain (rejoinedTask A))

end MergedNeverBack

/-- Work on main is never sent back, over every event of the copy's `step`: no task on main is sent back, but by the
settle's rejoin of one that implements nothing (LEGION 2026-12-18 20:16Z). -/
theorem step_merged_never_back : StepMergedNeverBack step := fun s e hc =>
  ⟨noneSentBack_of (mout_step s e hc), refused_of_step s e⟩

/-- Work on main is never sent back, over every run of events of the copy's `step`: no task on main at the start is
sent back at the end, but by the rejoins of one that implements nothing. -/
theorem run_merged_never_back : RunMergedNeverBack step := by
  intro s es hc
  induction es generalizing s with
  | nil => intro j _ _; exact ⟨0, Or.inl rfl, notSentBack_refl _⟩
  | cons e es ih =>
    obtain ⟨hlen, hc'⟩ := step_keeps_contract (e := e) hc
    have h1 := (step_merged_never_back s e hc).1
    intro j hj hm
    have n1 := h1 j hj hm
    have n2 := ih (step s e).1 hc' j (by rw [hlen]; exact hj) (by rw [onMain_of_step n1]; exact hm)
    have hr : runOf step s (e :: es) = runOf step (step s e).1 es := rfl
    rw [hr]
    exact runNotBack_cons n1 (mout_line (mout_step s e hc) j) n2

/-- info: 'Workflow.step_merged_never_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_merged_never_back
/-- info: 'Workflow.run_merged_never_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_merged_never_back

end Workflow
