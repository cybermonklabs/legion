import Cores.Workflow.Step

/-!
# What entering a task writes of the tasks

The proofs of the design rows (`Rows/*.lean`) read a task after a move enters it. `enter`, and each
function it calls, writes the list of tasks only at the index of the task it enters (`taskIndex` of
its id), and there keeps the task's id, place, count of returns, count of rounds and line (`key`):
it changes only the task's state, its wait or its told retro holds. `enter_frame` says so.

These lemmas read the copy alone: they import `Step.lean` and no other proof module.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

theorem id_bind {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := rfl

theorem ite_s_tasks {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.tasks = if c then a.s.tasks else b.s.tasks := by
  split <;> rfl

theorem ite_id_s_tasks {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).tasks = if c then (Stepping.s a).tasks else (Stepping.s b).tasks := by
  split <;> rfl

/-! ## Loops -/

/-- What a loop's pass hands on, whether it goes on or stops. -/
def ForInStep.val {β : Type} : ForInStep β → β
  | .yield b => b
  | .done b => b

theorem forIn_inv {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a b, P b → P (ForInStep.val (f a b))) : P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1
    | done y => exact h1

/-- `forIn_inv`, where the step may read that the element is one of the list's. -/
theorem forIn_inv_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (ForInStep.val (f a b))) : P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1 fun b hb => hs b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-! ## `taskIndex` reads only the ids -/

def firstIndex (id : String) : List String → Option Nat
  | [] => none
  | x :: xs => if x == id then some 0 else (firstIndex id xs).map (· + 1)

theorem taskIndex_loop (id : String) : ∀ (ts : List Task) (i : Nat),
    (Id.run (forIn ts ((none : Option (Nat × Bool)), i) fun t __s =>
        if (t.id == id) = true then pure (ForInStep.done (some (__s.snd, true), __s.snd))
        else pure (ForInStep.yield (none, __s.snd + 1)))).fst =
      (firstIndex id (ts.map (·.id))).map fun k => (i + k, true)
  | [], _ => rfl
  | t :: ts, i => by
    rw [List.forIn_cons]
    by_cases h : (t.id == id) = true
    · simp [h, firstIndex]
    · have ih := taskIndex_loop id ts (i + 1)
      simp only [h, Bool.false_eq_true, ↓reduceIte, List.map_cons, firstIndex, pure_bind] at ih ⊢
      simp only [Id.run] at ih ⊢
      rw [ih]
      cases firstIndex id (ts.map (·.id)) <;> simp [Nat.add_assoc, Nat.add_comm 1]

theorem taskIndex_eq (tasks : List Task) (id : String) :
    taskIndex tasks id = ((firstIndex id (tasks.map (·.id))).map fun k => (k, true)).getD (0, false) := by
  unfold taskIndex
  simp only [Id.run_bind]
  rw [taskIndex_loop id tasks 0]
  cases firstIndex id (tasks.map (·.id)) <;> simp

theorem taskIndex_of_ids {a b : List Task} (id : String) (h : a.map (·.id) = b.map (·.id)) :
    taskIndex a id = taskIndex b id := by
  rw [taskIndex_eq, taskIndex_eq, h]

theorem firstIndex_some_get : ∀ {id : String} {ids : List String} {k : Nat}, firstIndex id ids = some k →
    ids[k]? = some id
  | _, [], _, h => by simp [firstIndex] at h
  | id, x :: xs, k, h => by
    by_cases hx : (x == id) = true
    · simp only [firstIndex, hx, ↓reduceIte, Option.some.injEq] at h
      subst k
      simpa using beq_iff_eq.mp hx
    · cases hi : firstIndex id xs with
      | none => simp [firstIndex, hx, hi] at h
      | some n =>
        have hk : n + 1 = k := by simpa [firstIndex, hx, hi] using h
        subst k
        simpa using firstIndex_some_get hi

theorem firstIndex_first : ∀ {id : String} {ids : List String} {k : Nat}, firstIndex id ids = some k →
    ∀ j < k, ids[j]? ≠ some id
  | _, [], _, h => by simp [firstIndex] at h
  | id, x :: xs, k, h => by
    by_cases hx : (x == id) = true
    · simp only [firstIndex, hx, ↓reduceIte, Option.some.injEq] at h
      subst k
      intro j hj
      omega
    · cases hi : firstIndex id xs with
      | none => simp [firstIndex, hx, hi] at h
      | some n =>
        have hk : n + 1 = k := by simpa [firstIndex, hx, hi] using h
        subst k
        intro j hj
        cases j with
        | zero => simpa using fun h' => hx (beq_iff_eq.mpr h')
        | succ j => simpa using firstIndex_first hi j (by omega)

theorem firstIndex_none : ∀ {id : String} {ids : List String}, firstIndex id ids = none → id ∉ ids
  | _, [], _ => by simp
  | id, x :: xs, h => by
    by_cases hx : (x == id) = true
    · simp [firstIndex, hx] at h
    · cases hi : firstIndex id xs with
      | some n => simp [firstIndex, hx, hi] at h
      | none =>
        have := firstIndex_none hi
        simp only [List.mem_cons, not_or]
        exact ⟨fun h' => hx (beq_iff_eq.mpr h'.symm), this⟩

theorem firstIndex_of_first : ∀ {id : String} {ids : List String} {k : Nat}, ids[k]? = some id →
    (∀ j < k, ids[j]? ≠ some id) → firstIndex id ids = some k
  | _, [], _, h, _ => by simp at h
  | id, x :: xs, k, h, hf => by
    cases k with
    | zero =>
      have : x = id := by simpa using h
      simp [firstIndex, this]
    | succ k =>
      have hx : (x == id) = false := by
        have := hf 0 (by omega)
        simpa using this
      have ih := firstIndex_of_first (ids := xs) (k := k) (by simpa using h)
        (fun j hj => by simpa using hf (j + 1) (by omega))
      simp [firstIndex, hx, ih]

/-- The task `taskIndex` finds for an id, found again by its own id, is at the same index. -/
theorem taskIndex_getD_self (l : List Task) (id : String) :
    (taskIndex l (l.getD (taskIndex l id).1 default).id).1 = (taskIndex l id).1 := by
  cases hi : firstIndex id (l.map (·.id)) with
  | some k =>
    have hg := firstIndex_some_get hi
    have hf := firstIndex_first hi
    have hk : (taskIndex l id).1 = k := by simp [taskIndex_eq, hi]
    rw [hk]
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    have hget : l.getD k default = u := by simp [List.getD_eq_getElem?_getD, hu]
    rw [hget, hid, taskIndex_eq, firstIndex_of_first (by simpa using ⟨u, hu, hid⟩) hf]
    simp
  | none =>
    have hk : (taskIndex l id).1 = 0 := by simp [taskIndex_eq, hi]
    rw [hk]
    cases l with
    | nil => simp [taskIndex_eq, firstIndex]
    | cons a as => simp [taskIndex_eq, firstIndex]

/-! ## The frame -/

/-- What `enter` keeps of each task: its id, place, count of returns and line. -/
def key (t : Task) : String × Int64 × Int64 × List LineStep := (t.id, t.«at», t.pass, t.line)

/-- `b` is `a` but for the task at index `k`, which keeps its `key`. -/
def Frame (k : Nat) (a b : List Task) : Prop :=
  b.length = a.length ∧ (∀ j, j ≠ k → b.getD j default = a.getD j default) ∧
    key (b.getD k default) = key (a.getD k default)

theorem Frame.refl (k : Nat) (a : List Task) : Frame k a a := ⟨rfl, fun _ _ => rfl, rfl⟩

theorem Frame.of_eq {k : Nat} {a b : List Task} (h : b = a) : Frame k a b := h ▸ Frame.refl k a

theorem Frame.trans {k : Nat} {a b c : List Task} (h1 : Frame k a b) (h2 : Frame k b c) : Frame k a c :=
  ⟨h2.1.trans h1.1, fun j hj => (h2.2.1 j hj).trans (h1.2.1 j hj), h2.2.2.trans h1.2.2⟩

theorem Frame.ite {k : Nat} {a b d : List Task} {c : Prop} [Decidable c] (h1 : Frame k a b) (h2 : Frame k a d) :
    Frame k a (if c then b else d) := by
  split
  · exact h1
  · exact h2

theorem Frame.put {k : Nat} {a : List Task} {u : Task} (h : key u = key (a.getD k default)) :
    Frame k a (putTask a k u) := by
  unfold putTask
  refine ⟨List.length_set, fun j hj => ?_, ?_⟩
  · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
  · by_cases hk : k < a.length
    · simp [List.getD_eq_getElem?_getD, hk] at h ⊢
      exact h
    · rw [List.set_eq_of_length_le (by omega)]

theorem Frame.ids {k : Nat} {a b : List Task} (h : Frame k a b) : b.map (·.id) = a.map (·.id) := by
  apply List.ext_getElem (by simp [h.1])
  intro n h1 h2
  simp only [List.getElem_map]
  have hn : n < a.length := by simpa using h2
  have hn' : n < b.length := by simpa using h1
  by_cases hk : n = k
  · subst hk
    have := congrArg Prod.fst h.2.2
    simpa [key, List.getD_eq_getElem?_getD, hn, hn'] using this
  · have := h.2.1 n hk
    simp [List.getD_eq_getElem?_getD, hn, hn'] at this
    rw [this]

theorem Frame.taskIndex {k : Nat} {a b : List Task} (h : Frame k a b) (id : String) :
    Workflow.taskIndex b id = Workflow.taskIndex a id :=
  taskIndex_of_ids id h.ids

theorem Frame.key_eq {k : Nat} {a b : List Task} (h : Frame k a b) (j : Nat) :
    key (b.getD j default) = key (a.getD j default) := by
  by_cases hj : j = k
  · subst hj; exact h.2.2
  · rw [h.2.1 j hj]

/-! ## The functions that write no task -/

theorem emit_tasks (st : Stepping) (e : Effect) : (emit st e).2.s.tasks = st.s.tasks := rfl

theorem owe_tasks (st : Stepping) (kind : EffectKind) (o : Owe) : (owe st kind o).s.tasks = st.s.tasks := rfl

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks := by
  unfold tellEnded
  split <;> rfl

theorem forgetRunningAgent_tasks (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.tasks = st.s.tasks := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem rememberRunningAgent_tasks (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.tasks = st.s.tasks := by
  unfold rememberRunningAgent
  split <;> rfl

theorem rememberHeldRetroAgent_tasks (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.tasks = st.s.tasks := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | rfl | exact rememberRunningAgent_tasks _ _ _ _

theorem mootOwed_tasks (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.tasks = st.s.tasks := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => p.1.s.tasks = st.s.tasks) rfl
      (fun o p hp => by split <;> exact hp)

theorem closeOwed_tasks (st : Stepping) (m : Owed → Bool) (outcome : Core.Outcome) :
    (closeOwed st m outcome).s.tasks = st.s.tasks := by
  unfold closeOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => p.1.s.tasks = st.s.tasks) rfl
      (fun o p hp => by split <;> exact hp)

theorem mootAgentTask_tasks (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.s.tasks = st.s.tasks) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem mootAgentWaits_tasks (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (mootAgentWaits st of by_).s.tasks = st.s.tasks := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.s.tasks = st.s.tasks) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem mootAgentMember_tasks (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st task place by_).s.tasks = st.s.tasks :=
  mootAgentWaits_tasks st _ by_

/-- A member's wait writes no task: the task waits for nothing and stands where it stood. -/
theorem waitMember_tasks (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : (waitMember st t place step start since).s.tasks = st.s.tasks :=
  (rfl : (waitMember st t place step start since).s.tasks =
    (mootAgentMember st t.id place Core.EntrySuperseded).s.tasks).trans
    (mootAgentMember_tasks st t.id place Core.EntrySuperseded)

/-! ## The functions that write the task they enter -/

/-- Rewrites a goal's `.s.tasks` through every function above that writes no task, splitting each
`if` it meets on the way. -/
macro "tasks_kept" : tactic =>
  `(tactic| (repeat' (first
    | simp only [emit_tasks, tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks,
        mootAgentTask_tasks, mootAgentMember_tasks, waitMember_tasks, closeOwed_tasks, forgetRunningAgent_tasks,
        rememberHeldRetroAgent_tasks, id_pure, id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self]
    | split)))

theorem holdRetro_tasks (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    ∃ u, key u = key t ∧ (holdRetro st ti t hold ended).s.tasks = putTask st.s.tasks ti u := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact ⟨{ t with state := TaskHeldForChildren, wait := "", retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) },
      rfl, by tasks_kept⟩
  · exact ⟨{ t with state := TaskHeldForChildren, wait := "" }, rfl, by tasks_kept⟩

theorem awaitChildren_tasks (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) :
    ∃ u, key u = key t ∧ (awaitChildren st ti t mb c reason ended).s.tasks = putTask st.s.tasks ti u := by
  refine ⟨{ t with state := TaskAwaitingChildren }, rfl, ?_⟩
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  tasks_kept

/-- `holdsStart` writes at most the task at its id's index, keeping its key. -/
theorem holdsStart_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (holdsStart st t mb c reason ended).2.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · obtain ⟨u, hu, h⟩ := holdRetro_tasks st (taskIndex st.s.tasks t.id).1 { t with retroHeldMovedBack := mb } _ ended
    rw [h]
    exact Frame.put (hu.trans hk)
  · split
    · obtain ⟨u, hu, h⟩ := awaitChildren_tasks st (taskIndex st.s.tasks t.id).1 t mb c reason ended
      rw [h]
      exact Frame.put (hu.trans hk)
    · split
      · exact Frame.put hk
      · exact Frame.refl _ _

theorem waitAgent_tasks (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.tasks =
      putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with wait := WaitAgent } := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_tasks, mootAgentTask_tasks]

theorem takeMerge_tasks (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge st t step claim ended).s.tasks =
      putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_tasks, tellEnded_tasks, forgetRunningAgent_tasks]

/-- `enterReady` writes at most the task at its id's index, keeping its key. -/
theorem enterReady_frame (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks
      (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks,
    tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks, mootAgentMember_tasks,
    takeMerge_tasks]
  repeat' (first | apply Frame.ite | exact Frame.refl _ _ | exact Frame.put hk)

/-- `enterReady` at a step that is no merge writes no task. -/
theorem enterReady_tasks_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging)
    (fresh : Bool := false) :
    (enterReady st t step claim mb c reason ended fromAgent failed fresh).s.tasks = st.s.tasks := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks, tellEnded_tasks, owe_tasks,
    rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks, mootAgentMember_tasks]

/-! ## A group's entry -/

private theorem enterMember_tasks_fresh (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool) (hp : isStepPlace t p = true) :
    (enterMember st t p mb c reason told fa fd fresh).s.tasks = st.s.tasks := by
  have hm := (isStepPlace_eq_true hp).2.2
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · repeat' split <;> simp only [id_pure, id_run, emit_tasks, tellEnded_tasks,
      clearSignOff_tasks, mootOwed_tasks, mootAgentMember_tasks]
  · split
    · tasks_kept
    · exact enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hm fresh

/-- A member's entry at a step place writes no task. -/
theorem enterMember_tasks (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (hp : isStepPlace t p = true) :
    (enterMember st t p mb c reason told fa fd).s.tasks = st.s.tasks :=
  enterMember_tasks_fresh st t p mb c reason told fa fd false hp

private theorem clearSignOff_group (st : Stepping) (t : Task) : (clearSignOff st t).group = st.group := by
  unfold clearSignOff
  split <;> rfl

private theorem ite_group {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).group = if c then a.group else b.group := by
  split <;> rfl

private theorem ite_id_group {c : Prop} [Decidable c] (a b : Id Stepping) :
    Stepping.group (@ite (Id Stepping) c _ a b) = if c then Stepping.group a else Stepping.group b := by
  split <;> rfl

private theorem tellEnded_group (st : Stepping) (n : Notice) : (tellEnded st n).group = st.group := by
  unfold tellEnded
  split <;> rfl

private theorem emit_group (st : Stepping) (f : Effect) : (emit st f).2.group = st.group := rfl

private theorem owe_group (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).group = st.group := rfl

private theorem rememberRunningAgent_group (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).group = st.group := by
  unfold rememberRunningAgent
  split <;> rfl

private theorem mootOwed_group (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).group = st.group := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => p.1.group = st.group) rfl
      (fun _ _ hp => by split <;> exact hp)

private theorem mootAgentWaits_group (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (mootAgentWaits st of by_).group = st.group := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.group = st.group) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split <;> exact hp

private theorem mootAgentTask_group (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).group = st.group := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.group = st.group) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split <;> exact hp

private theorem mootAgentMember_group (st : Stepping) (id : String) (p : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st id p by_).group = st.group :=
  mootAgentWaits_group st _ by_

private theorem waitMember_group (st : Stepping) (t : Task) (p : Int64) (step : LineStep) (o : Owe)
    (since : Core.Time) : (waitMember st t p step o since).group = st.group :=
  mootAgentMember_group st t.id p Core.EntrySuperseded

private theorem forgetRunningAgent_group (st : Stepping) (task : String) :
    (forgetRunningAgent st task).group = st.group := by
  unfold forgetRunningAgent
  split
  · rfl
  · split <;> rfl

private theorem takeMerge_group (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge st t step claim ended).group = st.group := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_group, tellEnded_group, forgetRunningAgent_group]

theorem enterReady_group (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    (enterReady st t step claim mb c reason ended fromAgent failed).group = st.group := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_run, id_pure, id_bind, ite_group, ite_id_group, ite_self, emit_group,
    tellEnded_group, owe_group, rememberRunningAgent_group, mootOwed_group, mootAgentTask_group,
    mootAgentMember_group, takeMerge_group]

/-- info: 'Workflow.Rows.enterReady_group' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_group

/-- Entering a member leaves the caller's group take unchanged. -/
theorem enterMember_group (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) : (enterMember st t p mb c reason told fa fd).group = st.group := by
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_run, id_pure, id_bind, ite_group, ite_id_group, ite_self, emit_group,
    tellEnded_group, waitMember_group, mootOwed_group, mootAgentMember_group, clearSignOff_group, enterReady_group]

/-- info: 'Workflow.Rows.enterMember_group' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterMember_group

/-- The members' entries, each at a step place, write no task. -/
theorem enterMembers_tasks (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ p ∈ ps, isStepPlace t p = true) →
      (enterMembers st t mb c reason ps told).s.tasks = st.s.tasks
  | [], _, _, _ => rfl
  | p :: ps, st, told, h => by
    simp only [enterMembers]
    rw [enterMembers_tasks t mb c reason ps _ default (fun q hq => h q (List.mem_cons_of_mem _ hq)),
      enterMember_tasks _ _ _ _ _ _ _ _ _ (h p List.mem_cons_self)]

/-- A hand-off of a group's start writes no task, each member at a step place. -/
theorem handMembers_tasks (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping),
      (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      (handMembers ti start ps st).s.tasks = st.s.tasks
  | [], _, _ => rfl
  | p :: ps, st, h => by
    simp only [handMembers]
    split
    · exact handMembers_tasks ti start ps st (fun q hq => h q (List.mem_cons_of_mem _ hq))
    · have hm := enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed start.fresh (h p List.mem_cons_self)
      rw [handMembers_tasks ti start ps _ (fun q hq => by rw [hm]; exact h q (List.mem_cons_of_mem _ hq)), hm]

/-- Ending old runs can remove owed steps and open runs, and can append effects. It changes no other fields. -/
structure EndGroupEntryFrame (a b : Stepping) : Prop where
  stepping : b = { a with
    s := { a.s with owed := b.s.owed, openRuns := b.s.openRuns, lastEffect := b.s.lastEffect }
    effects := b.effects }
  append : ∃ suffix, b.effects = a.effects ++ suffix

private theorem EndGroupEntryFrame.refl (a : Stepping) : EndGroupEntryFrame a a :=
  ⟨rfl, ⟨[], (List.append_nil _).symm⟩⟩

private theorem EndGroupEntryFrame.trans {a b c : Stepping}
    (ab : EndGroupEntryFrame a b) (bc : EndGroupEntryFrame b c) : EndGroupEntryFrame a c := by
  obtain ⟨es, he⟩ := ab.append
  obtain ⟨fs, hf⟩ := bc.append
  exact ⟨bc.stepping.trans (by rw [ab.stepping]), ⟨es ++ fs, by rw [hf, he, List.append_assoc]⟩⟩

private theorem EndGroupEntryFrame.emit (st : Stepping) (e : Effect) :
    EndGroupEntryFrame st (Workflow.emit st e).2 :=
  ⟨rfl, ⟨_, rfl⟩⟩

private theorem EndGroupEntryFrame.mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    EndGroupEntryFrame st (Workflow.mootOwed st m by_) := by
  unfold Workflow.mootOwed
  simp only [Id.run_bind]
  split
  · refine EndGroupEntryFrame.trans ?_ ⟨rfl, ⟨[], (List.append_nil _).symm⟩⟩
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => EndGroupEntryFrame st p.1)
      (EndGroupEntryFrame.refl st) (fun _ _ h => by
        split
        · exact h
        · exact h.trans (EndGroupEntryFrame.emit _ _))
  ·
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => EndGroupEntryFrame st p.1)
      (EndGroupEntryFrame.refl st) (fun _ _ h => by
        split
        · exact h
        · exact h.trans (EndGroupEntryFrame.emit _ _))

private theorem endUnnamedGroupRun_frame (named : Nat) (st : Stepping) (run : OpenRun) :
    EndGroupEntryFrame st (endUnnamedGroupRun named st run) := by
  unfold endUnnamedGroupRun
  split
  · exact EndGroupEntryFrame.refl st
  · unfold endRunStopped
    dsimp only
    split
    · exact (EndGroupEntryFrame.mootOwed _ _ _).trans (EndGroupEntryFrame.emit _ _)
    · exact EndGroupEntryFrame.emit _ _

theorem endGroupEntryRuns_frame (st : Stepping) (t : Task) (last : Int64) :
    EndGroupEntryFrame st (endGroupEntryRuns st t last) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping),
      EndGroupEntryFrame x (rs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact EndGroupEntryFrame.refl
    | cons run rs ih =>
      intro x
      exact (endUnnamedGroupRun_frame _ x run).trans (ih _)
  exact (walk _ st).trans ⟨rfl, ⟨[], (List.append_nil _).symm⟩⟩

theorem endGroupEntryRuns_tasks (st : Stepping) (t : Task) (last : Int64) :
    (endGroupEntryRuns st t last).s.tasks = st.s.tasks :=
  congrArg (·.s.tasks) (endGroupEntryRuns_frame st t last).stepping

theorem endGroupEntryRuns_attests (st : Stepping) (t : Task) (last : Int64) :
    (endGroupEntryRuns st t last).s.attests = st.s.attests :=
  congrArg (·.s.attests) (endGroupEntryRuns_frame st t last).stepping

theorem endGroupEntryRuns_evidence (st : Stepping) (t : Task) (last : Int64) :
    (endGroupEntryRuns st t last).s.evidence = st.s.evidence :=
  congrArg (·.s.evidence) (endGroupEntryRuns_frame st t last).stepping

/-- A group's entry writes the task only to clear what its group took. -/
theorem enterGroup_tasks (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (ht : isStepPlace t t.«at» = true) :
    (enterGroup st t mb c reason ended).s.tasks =
      putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with groupTaken := [], groupReturnTo := 0 } := by
  unfold enterGroup
  dsimp only
  rw [enterMembers_tasks, mootAgentTask_tasks, endGroupEntryRuns_tasks]
  intro p hp
  have h := mem_groupOf_isStepPlace (t := t) ht hp
  exact h

/-- `enter` writes at most the task at its id's index, keeping its key. -/
theorem enter_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  have h1 := holdsStart_frame (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (by rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact hk)
  rw [clearSignOff_tasks, forgetRunningAgent_tasks] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := h1.taskIndex t.id
  have hself := taskIndex_getD_self st2.s.tasks t.id
  rw [hi] at hself
  rw [hi]
  split
  · rw [rememberHeldRetroAgent_tasks]; exact h1
  · apply h1.trans
    split
    · rename_i hg
      have hsp := ((Bool.and_eq_true _ _).mp hg).2
      rw [enterGroup_tasks _ _ _ _ _ _ hsp, hself]
      exact Frame.put rfl
    split
    · apply Frame.of_eq
      simp only [tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          rw [hself]
          exact Frame.put rfl
      · have := enterReady_frame st2 (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
          (stepAt (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»).1
          (claimOf st2.s (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»)
          mb c reason ended false default (by rw [hself])
        rw [hself] at this
        exact this

end Workflow.Rows
