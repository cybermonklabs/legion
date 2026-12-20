import Cores.Workflow.MergedFailureReads

/-!
# MergedFailureJoin: a join the failure's settle reads as stale was stale on the report's input (INFRA-6532)

The settle of a failure that names only work on main reads each task's join on its snapshot of the tasks,
`(finishAttested (MergedFailureReads.preSettle s t r)).s.tasks` (`settled` in `settleAttestations`). That snapshot is
the report's input tasks but for the reporting task `T` (`Case.task s r`, at `Case.index s r`), whose joined head and
inputs rule 17 writes and which the move on moves, and for tasks made done from passed. `joinedCurrent` reads of the
tasks each task's id, needs and line (`DoneOnly.shape`), and the heads and passing of each task it joins
(`SettleAttest.view`). `T` runs at its step, so it has not passed: a join that reads `T` is not ready on the input, and
every other join reads one value on both lists (`joinedCurrent_report`).
-/

namespace Workflow
namespace MergedFailureJoin

open MergedFailureReads

/-! ## Two task lists that differ only where no join of a passed task reads -/

/-- `b` keeps the number of `a`'s tasks, each task's id, needs and line, and every field a join reads of each task but
the one at `j`. -/
structure JoinFrame (a b : List Task) (j : Nat) : Prop where
  length : b.length = a.length
  shape : ∀ i, DoneOnly.shape (b.getD i default) = DoneOnly.shape (a.getD i default)
  view : ∀ i, i ≠ j → SettleAttest.view (b.getD i default) = SettleAttest.view (a.getD i default)

theorem JoinFrame.refl (a : List Task) (j : Nat) : JoinFrame a a j := ⟨rfl, fun _ => rfl, fun _ _ => rfl⟩

theorem JoinFrame.trans {a b c : List Task} {j : Nat} (h1 : JoinFrame a b j) (h2 : JoinFrame b c j) :
    JoinFrame a c j :=
  ⟨h2.length.trans h1.length, fun i => (h2.shape i).trans (h1.shape i),
    fun i hi => (h2.view i hi).trans (h1.view i hi)⟩

theorem map_eq_of_getD {β : Type} (f : Task → β) {a b : List Task} (hl : b.length = a.length)
    (h : ∀ i, f (b.getD i default) = f (a.getD i default)) : b.map f = a.map f := by
  apply List.ext_getElem (by simp [hl])
  intro k hb ha
  simp only [List.getElem_map]
  have := h k
  rwa [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using hb),
    List.getElem?_eq_getElem (by simpa using ha), Option.getD_some, Option.getD_some] at this

theorem JoinFrame.shapes {a b : List Task} {j : Nat} (h : JoinFrame a b j) :
    b.map DoneOnly.shape = a.map DoneOnly.shape :=
  map_eq_of_getD _ h.length h.shape

theorem JoinFrame.ids {a b : List Task} {j : Nat} (h : JoinFrame a b j) : b.map (·.id) = a.map (·.id) :=
  map_eq_of_getD _ h.length fun i => (DoneOnly.shape_eq (h.shape i)).1

theorem shape_of_view {u v : Task} (h : SettleAttest.view u = SettleAttest.view v) :
    DoneOnly.shape u = DoneOnly.shape v := by
  obtain ⟨h1, h2, h3, -⟩ := SettleAttest.view_eq h
  simp only [DoneOnly.shape, h1, h2, h3]

theorem JoinFrame.set {l : List Task} {j : Nat} {x : Task}
    (hx : DoneOnly.shape x = DoneOnly.shape (l.getD j default)) : JoinFrame l (l.set j x) j := by
  refine ⟨by simp, fun i => ?_, fun i hi => by rw [SettleFrame.getD_set_ne hi]⟩
  by_cases hij : i = j
  · subst hij
    by_cases hl : i < l.length
    · rw [SettleFrame.getD_set_self hl]
      exact hx
    · rw [List.set_eq_of_length_le (by omega)]
  · rw [SettleFrame.getD_set_ne hij]

/-- A task made done from passed keeps its view: it passed before and after. -/
theorem view_doneOrSame {x y : Task} (h : SettleFrame.DoneOrSame x y) :
    SettleAttest.view y = SettleAttest.view x := by
  rcases h with rfl | ⟨hp, rfl⟩
  · rfl
  · simp [SettleAttest.view, stepsPassed, hp]

theorem JoinFrame.of_frame {a b : Stepping} {j : Nat} (hF : SettleFrame.Frame j a b)
    (hj : DoneOnly.shape (b.s.tasks.getD j default) = DoneOnly.shape (a.s.tasks.getD j default)) :
    JoinFrame a.s.tasks b.s.tasks j := by
  refine ⟨hF.1.length, fun i => ?_, fun i hi => view_doneOrSame (hF.2 i hi)⟩
  by_cases hij : i = j
  · subst hij
    exact hj
  · exact shape_of_view (view_doneOrSame (hF.2 i hij))

/-! ## The join on two such lists -/

theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by
  induction l generalizing init with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, List.forIn_cons, h x List.mem_cons_self]
    congr 1
    funext r
    cases r with
    | done b => rfl
    | yield b => exact ih b fun a ha => h a (List.mem_cons_of_mem _ ha)

/-- A loop whose every step from an unanswered state holds `P` of its element and stays unanswered, or stops with a
result, holds `P` of each element where it ends unanswered. -/
theorem forIn_none_all {α R A : Type} (P : α → Prop) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (P a ∧ ∃ acc', f a (none, acc) = .yield (none, acc')) ∨
      ∃ r acc', f a (none, acc) = .done (some r, acc')) :
    ∀ (L : List α) (acc : A), (forIn L ((none : Option R), acc) f).1 = none → ∀ a ∈ L, P a
  | [], _, _ => fun _ h => by simp at h
  | a :: L, acc, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨hp, acc', he⟩ | ⟨r, acc', he⟩
    · rw [he] at hn
      intro b hb
      rcases List.mem_cons.mp hb with rfl | hb
      · exact hp
      · exact forIn_none_all P f hf L acc' hn b hb
    · rw [he] at hn
      simp at hn

/-- A loop whose only early stop is with the result `v` ends with no result or with `v`. -/
theorem forIn_some_val {α R A : Type} (v : R) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (∃ acc', f a (none, acc) = .yield (none, acc')) ∨ ∃ acc', f a (none, acc) = .done (some v, acc')) :
    ∀ (L : List α) (acc : A) (r : R), (forIn L ((none : Option R), acc) f).1 = some r → r = v
  | [], _, _, h => by simp at h
  | a :: L, acc, r, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨acc', he⟩ | ⟨acc', he⟩
    · rw [he] at hn
      exact forIn_some_val v f hf L acc' r hn
    · rw [he] at hn
      exact (Option.some.inj hn).symm

/-- Where the join of `M` is ready, it finds each task it joins, and each passed. -/
theorem joinInputs_found (tasks : List Task) (M : Task) (hr : (joinInputs tasks M).2 = true) :
    ∀ id ∈ M.needs ++ implementationInputs tasks M,
      (taskOf tasks id).2 = true ∧ stepsPassed (taskOf tasks id).1 = true := by
  unfold joinInputs at hr
  simp only [Id.run_bind] at hr
  revert hr
  generalize M.needs ++ implementationInputs tasks M = L
  intro hr
  split at hr
  · rename_i r heq
    have hv := forIn_some_val ([], false) _ (fun a acc => by
      dsimp only
      split
      · exact Or.inr ⟨_, rfl⟩
      · split <;> exact Or.inl ⟨_, rfl⟩) L [] r heq
    rw [hv] at hr
    exact absurd hr (by decide)
  · rename_i heq
    refine forIn_none_all (fun id => (taskOf tasks id).2 = true ∧ stepsPassed (taskOf tasks id).1 = true) _
      (fun a acc => ?_) L [] heq
    dsimp only
    split
    · exact Or.inr ⟨_, _, rfl⟩
    · rename_i hc
      refine Or.inl ⟨?_, ?_⟩
      · simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
        exact ⟨by simpa using hc.1.1, by simpa using hc.1.2⟩
      · split <;> exact ⟨_, rfl⟩

theorem ready_of_joinedCurrent {tasks : List Task} {M : Task} (h : joinedCurrent tasks M = true) :
    (joinInputs tasks M).2 = true := by
  unfold joinedCurrent at h
  revert h
  generalize joinInputs tasks M = p
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp
  · intro _
    rfl

/-- On lists of one shape and, but at `j`, one view, the join of `M` ready on `a` is the same on `b`, where the task at
`j` has not passed: the join reads no task that has not passed. -/
theorem joinInputs_frame {a b : List Task} {j : Nat} (hR : JoinFrame a b j)
    (hj : stepsPassed (a.getD j default) = false) (M : Task) (hr : (joinInputs a M).2 = true) :
    joinInputs b M = joinInputs a M := by
  have himp : implementationInputs b M = implementationInputs a M :=
    DoneOnly.implementationInputs_shape hR.shapes rfl
  have hfound := joinInputs_found a M hr
  have hread : ∀ id ∈ M.needs ++ implementationInputs a M,
      (taskOf b id).2 = (taskOf a id).2 ∧ SettleAttest.view (taskOf b id).1 = SettleAttest.view (taskOf a id).1 := by
    intro id hid
    obtain ⟨hok, hsp⟩ := hfound id hid
    revert hok hsp
    unfold taskOf
    rw [SettleAttest.taskIndex_ids hR.ids id]
    generalize taskIndex a id = p
    obtain ⟨i, ok⟩ := p
    cases ok
    · intro hok
      exact absurd hok Bool.false_ne_true
    · intro _ hsp
      have hsp' : stepsPassed (a.getD i default) = true := hsp
      have hij : i ≠ j := by
        rintro rfl
        rw [hj] at hsp'
        exact Bool.false_ne_true hsp'
      exact ⟨rfl, hR.view i hij⟩
  unfold joinInputs
  rw [himp]
  simp only [Id.run]
  congr 1
  apply forIn_congr_mem
  intro id hid acc
  obtain ⟨hok, hv⟩ := hread id hid
  obtain ⟨-, -, -, hp, hjh, hs⟩ := SettleAttest.view_eq hv
  try dsimp only
  generalize taskOf b id = p at hok hp hjh hs ⊢
  generalize taskOf a id = q at hok hp hjh hs ⊢
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hp hjh hs ⊢
  subst hok
  rw [hp, hjh, hs]

theorem joinedCurrent_frame {a b : List Task} {j : Nat} (hR : JoinFrame a b j)
    (hj : stepsPassed (a.getD j default) = false) (M : Task) (h : joinedCurrent a M = true) :
    joinedCurrent b M = true := by
  have e := joinInputs_frame hR hj M (ready_of_joinedCurrent h)
  have hc : joinedCurrent b M = joinedCurrent a M := by
    unfold joinedCurrent
    rw [e]
  rw [hc]
  exact h

/-! ## The report's input tasks and the settle's snapshot -/

theorem recordDefect_tasks (x : Stepping) (T failed : Task) (role head summary record key : String) (b : Bool) :
    (recordDefect x T failed role head summary record key b).s.tasks = x.s.tasks := by
  unfold recordDefect
  first | rfl | (split; rfl)

theorem tellFailStands_tasks (x : Stepping) (T : Task) (role head claim : String) (failed : List String) :
    (tellFailStands x T role head claim failed).s.tasks = x.s.tasks := by
  unfold Workflow.tellFailStands Workflow.tellOnce
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

theorem recordMergedDefects_tasks (st : Stepping) (T : Task) (row : Row) (r : Report) :
    (recordMergedDefects st T row r).2.s.tasks = st.s.tasks := by
  have hf : ∀ (tasks : List Task) (ids : List String) (x : Stepping) (k : String) (b : Bool),
      (ids.foldl (fun x id => recordDefect x T (taskOf tasks id).1 r.role r.commit row.summary row.record k b)
        x).s.tasks = x.s.tasks := by
    intro tasks ids
    induction ids with
    | nil => intro x _ _; rfl
    | cons id ids ih => intro x k b; rw [List.foldl_cons, ih, recordDefect_tasks]
  unfold recordMergedDefects
  dsimp only
  generalize onMainFailure st.s (namedFailed st.s T row) = b
  generalize (namedFailed st.s T row).filter (fun id => onMain (taskOf st.s.tasks id).1) = ids
  have hx := hf st.s.tasks ids st (if b = true then r.key else "") b
  cases b
  · exact hx
  · rw [tellFailStands_tasks]
    exact hx

section
variable {s : State} {t : Core.Time} {r : Report}

theorem takenSt_tasks (hc : Case.current s r = true)
    (hst : (Case.stands s r == StepPhase) = false ∨ s.attests = true) :
    (takenSt s t r).s.tasks = s.tasks ∨ (takenSt s t r).s.tasks = joinedTasks s r := by
  cases ha : s.attests
  · have hst' : (Case.stands s r == StepPhase) = false := by
      rcases hst with h | h
      · exact h
      · rw [ha] at h
        exact absurd h (by decide)
    rw [takenSt_off ha hst']
    exact Or.inl rfl
  · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
    rw [hE]
    exact Or.inr rfl

theorem stepTaken_tasks (hc : Case.current s r = true) :
    (stepTaken s t r).s.tasks = s.tasks ∨ (stepTaken s t r).s.tasks = joinedTasks s r := by
  cases ha : s.attests
  · rw [stepTaken_off ha hc]
    exact Or.inl rfl
  · have e : (stepTaken s t r).s.tasks = (takenSt s t r).s.tasks := by
      unfold stepTaken
      split <;> rfl
    rw [e]
    exact takenSt_tasks hc (Or.inr ha)

theorem joinedTasks_frame (s : State) (r : Report) : JoinFrame s.tasks (joinedTasks s r) (Case.index s r) := by
  unfold joinedTasks
  split
  · exact JoinFrame.refl _ _
  · exact JoinFrame.set rfl

/-- The failure's stepping: rule 17's join of `T` written, or nothing, and the defects recorded. -/
theorem failSt_frame (h : Prem s r) : JoinFrame s.tasks (failSt s t r).s.tasks (Case.index s r) := by
  have hc : Case.current s r = true := h.current
  have key : (failSt s t r).s.tasks = s.tasks ∨ (failSt s t r).s.tasks = joinedTasks s r := by
    unfold failSt failureSt
    by_cases hV : (Case.stands s r == Reviewing) = true
    · have hst : (Case.stands s r == StepPhase) = false := by
        have : Case.stands s r = Reviewing := by simpa using hV
        rw [this]
        decide
      simp only [hV, ↓reduceIte]
      unfold reviewSt
      rw [recordMergedDefects_tasks]
      exact takenSt_tasks hc (Or.inl hst)
    · simp only [hV, Bool.false_eq_true, ↓reduceIte]
      unfold testFailSt
      rw [recordMergedDefects_tasks]
      exact stepTaken_tasks hc
  rcases key with e | e <;> rw [e]
  · exact JoinFrame.refl _ _
  · exact joinedTasks_frame s r

/-- The move on of `T` moves `T` alone, keeping its id, needs and line, and makes other tasks done only from passed. -/
theorem failMove_frame (h : Prem s r) : JoinFrame s.tasks (failMove s t r).s.tasks (Case.index s r) := by
  have h1 := failSt_frame (t := t) h
  have hlen : Case.index s r < (failSt s t r).s.tasks.length := by
    rw [h1.length]
    exact h.valid.found.1
  have hN : ((failSt s t r).s.tasks.map (·.id)).Nodup := by
    rw [h1.ids]
    exact h.contract.1
  unfold failMove
  refine h1.trans (JoinFrame.of_frame (SettleFrame.moveOn_frame _ _ _ _ _ hlen hN).1 ?_)
  rcases MergedFailureFrames.moveOn_task_shape (failSt s t r) (Case.index s r) (carried s t r) (ended s t r)
      { worked s t r with result := ResultFailed } hlen hN with ⟨hk, -⟩ | ⟨e1, e2, e3, -⟩
  · simp only [MergedFailureFrames.key6, Prod.mk.injEq] at hk
    obtain ⟨k1, k2, k3, -⟩ := hk
    simp only [DoneOnly.shape, k1, k2, k3]
  · simp only [DoneOnly.shape, e1, e2, e3]

theorem rateStep_tasks (x : Stepping) : (rateStep s t r x).s.tasks = x.s.tasks := by
  unfold rateStep
  split <;> rfl

theorem readStep_tasks (x : Stepping) : (readStep s t r x).s.tasks = x.s.tasks := by
  unfold readStep
  split <;> rfl

theorem preSettle_frame (h : Prem s r) :
    JoinFrame s.tasks (MergedFailureReads.preSettle s t r).s.tasks (Case.index s r) := by
  unfold MergedFailureReads.preSettle
  rw [readStep_tasks, rateStep_tasks]
  exact failMove_frame h

/-- A current report of a failure runs its task at its step: taken, the task has not passed (rule 6, `OfTask`), and
a failure stands at a step's phase, which only a running or passed task stands at. -/
theorem task_not_passed (h : Prem s r) : stepsPassed (s.tasks.getD (Case.index s r) default) = false := by
  have hnp : (Case.task s r).state ≠ TaskPassed := h.taken.1.1.1.2.2.2
  have hst : standing (Case.task s r) = Testing ∨ standing (Case.task s r) = StepPhase ∨
      standing (Case.task s r) = Reviewing := by
    rcases readsFailure_of h.named with ⟨hT | hT, -⟩ | hV
    · exact Or.inl hT
    · exact Or.inr (Or.inl hT)
    · exact Or.inr (Or.inr hV)
  show stepsPassed (Case.task s r) = false
  generalize Case.task s r = T at hnp hst
  by_cases hrun : T.state = TaskRunning
  · unfold stepsPassed
    rw [hrun]
    decide
  · exfalso
    have e1 : (T.state == TaskRunning || T.state == TaskPassed) = false := by
      simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne, ne_eq]
      exact ⟨hrun, hnp⟩
    revert hst
    unfold standing
    simp only [e1, Bool.false_eq_true, ↓reduceIte]
    generalize (T.state == TaskHeldForChildren || T.state == TaskHeld) = c1
    generalize (T.state == TaskAwaitingChildren) = c2
    generalize (T.state == TaskVerifying) = c3
    cases c1 <;> cases c2 <;> cases c3 <;> simp only [Bool.false_eq_true, ↓reduceIte] <;> decide

end

/-- The settle's snapshot of the tasks reads a join as stale only where the report's input tasks do. -/
theorem joinedCurrent_report {s : State} {t : Core.Time} {r : Report} (h : MergedFailureReads.Prem s r) (M : Task)
    (hX : joinedCurrent (finishAttested (MergedFailureReads.preSettle s t r)).s.tasks M = false) :
    joinedCurrent s.tasks M = false := by
  rw [SettleAttest.joinedCurrent_view (SettleAttest.finishAttested_rows_view _).2] at hX
  cases hc : joinedCurrent s.tasks M
  · rfl
  · rw [joinedCurrent_frame (preSettle_frame (t := t) h) (task_not_passed h) M hc] at hX
    exact absurd hX (by decide)

/-! ## The axioms check -/

/-- info: 'Workflow.MergedFailureJoin.joinedCurrent_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinedCurrent_report

end MergedFailureJoin
end Workflow
