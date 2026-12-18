import Cores.Workflow.MergedNeverBackReport

/-!
# Over every step and every run: work on main is never sent back

`step_merged_never_back`: every event of the copy's `step`, from every state whose tasks meet the rows' contract,
sends back no task whose work is on main (`onMain`: its own pull request merged to main, or a person merged its passed
head outside it) (`NoneSentBack`, through the walk `MergedNeverBackWalk.lean` from each event's input,
`MergedNeverBackReport.lean`), and refuses a current failure that names only such tasks (`MergedFailureRefused`).
`run_merged_never_back`: no task on main at the start of a run of events, and on main at its end, is sent back.
`step_flag_at_loaded_head` and `run_flag_at_loaded_head`: the loader's ancestry fact holds after a step, or at the end
of a run, only of a task that held it at the start, at the same passed head (`FlagAtLoadedHead`), the head the loader
computed it at (WF-OM1).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

/-- Every task of the input, on main or not, is not sent back as `NotSentBack` reads it; its last condition is empty
for a task whose work is off main in the output. -/
theorem notSentBack_all {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    NotSentBack (s.tasks.getD j default) (out.1.tasks.getD j default) := by
  obtain ⟨x, hx, hk⟩ := h
  rw [hx]
  obtain ⟨⟨hc, hps, hpm, hf, hfall⟩, hb⟩ := hk.task j
  exact ⟨(core_eq hc).1, hps, hpm, hf, hfall, hb⟩

theorem noneSentBack_of {s : State} {out : State × List Effect} (h : MOut s out) : NoneSentBack s out :=
  fun j _ _ => notSentBack_all h j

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
  intro hk hJ hC hl hn hall
  have he : step s e = report s e.«at» e.report := by
    unfold step
    simp only [hk, beq_self_eq_true, ↓reduceIte]
  rw [he]
  exact report_refuses_main hJ hC hl hn hall

/-- A step keeps the task count, and each task's id and line, so the rows' contract. -/
theorem step_keeps_contract {s : State} {e : Event} (hc : Rows.Contract s) :
    (step s e).1.tasks.length = s.tasks.length ∧ Rows.Contract (step s e).1 := by
  obtain ⟨x, hx, hk⟩ := mout_step s e hc
  rw [hx]
  have hcore : x.s.tasks.map core = s.tasks.map core := hk.cores
  have hline : ∀ u ∈ x.s.tasks, ∃ v ∈ s.tasks, v.line = u.line := by
    intro u hu
    have hm : core u ∈ s.tasks.map core := by rw [← hcore]; exact List.mem_map_of_mem hu
    obtain ⟨v, hv, he⟩ := List.mem_map.1 hm
    exact ⟨v, hv, (core_eq he).2.2⟩
  refine ⟨hk.2.1, by rw [ids_of_core hcore]; exact hc.1, fun u hu => ?_, fun u hu => ?_⟩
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

/-- Every task of a run's first state is not sent back at its end, as `NotSentBack` reads it. -/
theorem run_notSentBack_all (s : State) (es : List Event) (hc : Rows.Contract s) (j : Nat) :
    NotSentBack (s.tasks.getD j default) ((runOf step s es).tasks.getD j default) := by
  induction es generalizing s with
  | nil => exact notSentBack_refl _
  | cons e es ih =>
    obtain ⟨-, hc'⟩ := step_keeps_contract (e := e) hc
    have hr : runOf step s (e :: es) = runOf step (step s e).1 es := rfl
    rw [hr]
    exact notSentBack_trans (notSentBack_all (mout_step s e hc) j) (ih (step s e).1 hc')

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

/-- Work on main is never sent back, over every event of the copy's `step`. -/
theorem step_merged_never_back : StepMergedNeverBack step := fun s e hc =>
  ⟨noneSentBack_of (mout_step s e hc), refused_of_step s e⟩

/-- Work on main is never sent back, over every run of events of the copy's `step`. -/
theorem run_merged_never_back : RunMergedNeverBack step :=
  fun s es hc j _ _ => run_notSentBack_all s es hc j

/-- The ancestry fact follows the passed head it was read at, over every event of the copy's `step`. -/
theorem step_flag_at_loaded_head : ∀ s e, Rows.Contract s → FlagAtLoadedHead s (step s e).1 :=
  fun s e hc j h => (notSentBack_all (mout_step s e hc) j).2.2.2.1 h

/-- The ancestry fact follows the passed head it was read at, over every run of events of the copy's `step`: at the
end of a run it holds only of a task that held it at the start, at the same passed head. -/
theorem run_flag_at_loaded_head : ∀ s es, Rows.Contract s → FlagAtLoadedHead s (runOf step s es) :=
  fun s es hc j h => (run_notSentBack_all s es hc j).2.2.2.1 h

/-- Over every run of events of the copy's `step`: a task on main at the start whose own pull request merged, or that
is passed, is on main at the end, with no return counted, no earlier place, and its pass and done state kept. This is
`run_merged_never_back` as it read before the ancestry fact followed the head, for every task but one on main by that
fact alone and not passed, whose fact falls where it passes again at a new head. -/
theorem run_merged_stays : ∀ s es, Rows.Contract s → ∀ j, onMain (s.tasks.getD j default) = true →
    (onMainByOwnPullRequest (s.tasks.getD j default) = true ∨ stepsPassed (s.tasks.getD j default) = true) →
    onMain ((runOf step s es).tasks.getD j default) = true ∧
      ((runOf step s es).tasks.getD j default).pass = (s.tasks.getD j default).pass ∧
      (s.tasks.getD j default).«at» ≤ ((runOf step s es).tasks.getD j default).«at» ∧
      (stepsPassed (s.tasks.getD j default) = true → stepsPassed ((runOf step s es).tasks.getD j default) = true) ∧
      (isDone (s.tasks.getD j default) = true → isDone ((runOf step s es).tasks.getD j default) = true) ∧
      ((s.tasks.getD j default).state = TaskDone → ((runOf step s es).tasks.getD j default).state = TaskDone) := by
  intro s es hc j hm ho
  have h := run_notSentBack_all s es hc j
  have hs := notSentBack_stays h hm ho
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
