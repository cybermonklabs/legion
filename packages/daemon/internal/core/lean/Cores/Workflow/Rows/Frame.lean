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

theorem withdrawAgentWaits_tasks (st : Stepping) (m : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (withdrawAgentWaits st m by_).s.tasks = st.s.tasks := by
  unfold withdrawAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.s.tasks = st.s.tasks) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem mootAgentTask_tasks (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks :=
  withdrawAgentWaits_tasks st _ by_

theorem bindMergePull_frame (st : Stepping) (ti : Nat) :
    Frame ti st.s.tasks (bindMergePull st ti).s.tasks := by
  unfold bindMergePull
  dsimp only
  split
  · exact Frame.refl _ _
  · exact Frame.put rfl

theorem oweRerun_tasks (st : Stepping) (ti : Nat) (why : String) :
    (oweRerun st ti why).s.tasks = st.s.tasks := oweRerun_keeps_tasks st ti why

private theorem supersedeReruns_tasks (st : Stepping) (t : Task) :
    (supersedeReruns st t).s.tasks = st.s.tasks := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure, withdrawAgentWaits_tasks]
  apply forIn_inv _ _ _ (fun p : Stepping => p.s.tasks = st.s.tasks) rfl
  intro place p hp
  split
  · exact (mootOwed_tasks _ _ _).trans hp
  · exact hp

private theorem rerunAgain_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (fresh : Bool) :
    Frame ti st.s.tasks (rerunAgain st ti why stale fresh).s.tasks := by
  unfold rerunAgain
  simp only [ite_s_tasks, oweRerun_tasks, ite_self, supersedeReruns_tasks, clearAcceptance_keeps_tasks]
  exact (bindMergePull_frame st ti).trans (Frame.put rfl)

private theorem carryLegacyApproval_frame (st : Stepping) (ti : Nat) (head : String) (discarded : Bool) :
    Frame ti st.s.tasks (carryLegacyApproval st ti head discarded).s.tasks := by
  unfold carryLegacyApproval
  simp only [Id.run_pure, Id.run_bind, id_run, id_pure, id_bind]
  generalize legacyReviewPlace (st.s.tasks.getD ti default) (mergePlace (st.s.tasks.getD ti default)) = p
  obtain ⟨place, eligible⟩ := p
  dsimp only
  split
  · exact Frame.refl _ _
  · split
    · exact Frame.refl _ _
    · split
      · unfold markApprovalRerunUnavailable
        rw [ite_s_tasks, ite_self]
        exact Frame.refl _ _
      · split
        · exact Frame.refl _ _
        · split
          · exact Frame.refl _ _
          · split
            · exact Frame.refl _ _
            · let x := { st with s.pullRequest.resetWhy := missingPriorApproval }
              have htail : ∀ b : Bool, Frame ti x.s.tasks
                  (if b then rerunAgain x ti missingPriorApproval [place] false else x).s.tasks := by
                intro b
                cases b
                · exact Frame.refl _ _
                · exact rerunAgain_frame x ti missingPriorApproval [place] false
              exact htail (standing (st.s.tasks.getD ti default) == Merging)

theorem checkMergerApproval_frame (st : Stepping) (ti : Nat) :
    Frame ti st.s.tasks (checkMergerApproval st ti).2.s.tasks := by
  unfold checkMergerApproval
  dsimp only
  split
  · unfold discardUnbackedApproval
    dsimp only
    split
    · exact Frame.refl _ _
    · exact carryLegacyApproval_frame _ _ _ _
  · exact Frame.refl _ _

private theorem tellMergerApproval_tasks (st : Stepping) (ti : Nat) :
    (tellMergerApproval st ti).s.tasks = st.s.tasks := by
  unfold tellMergerApproval
  dsimp only [Id.run, pure, bind]
  simp only [apply_ite Stepping.s, apply_ite State.tasks, emit_tasks, ite_self]

theorem tellMerger_frame (st : Stepping) (ti : Nat) :
    Frame ti st.s.tasks (tellMerger st ti).s.tasks := by
  unfold tellMerger
  rw [tellMergerApproval_tasks]
  exact checkMergerApproval_frame st ti

private theorem afterEntry_frame (st : Stepping) (t : Task) (step : LineStep) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (afterEntry st t step).s.tasks := by
  unfold afterEntry
  split
  · exact Frame.refl _ _
  · dsimp only
    let ti := (taskIndex st.s.tasks t.id).1
    generalize h : (if !t.reruns.isEmpty then oweRerun st ti (st.s.tasks.getD ti default).rerunWhy else st) = s
    have ht : s.s.tasks = st.s.tasks := by rw [← h, ite_s_tasks, oweRerun_tasks, ite_self]
    have hf : Frame ti st.s.tasks (checkMergerApproval s ti).2.s.tasks := by
      rw [← ht]
      exact checkMergerApproval_frame _ _
    generalize hc : checkMergerApproval s ti = checked at hf ⊢
    rcases checked with ⟨changed, out⟩
    simp only [ite_s_tasks, tellMergerApproval_tasks, ite_self]
    exact hf

/-! ## The functions that write the task they enter -/

/-- Rewrites a goal's `.s.tasks` through every function above that writes no task, splitting each
`if` it meets on the way. -/
macro "tasks_kept" : tactic =>
  `(tactic| (repeat' (first
    | simp only [emit_tasks, tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks,
        mootAgentTask_tasks, closeOwed_tasks, forgetRunningAgent_tasks, rememberHeldRetroAgent_tasks, id_pure,
        id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self]
    | split)))

theorem holdRetro_tasks (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    ∃ u, key u = key t ∧ (holdRetro st ti t hold ended).s.tasks = putTask st.s.tasks ti u := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact ⟨{ t with state := TaskHeldForChildren, retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) },
      rfl, by tasks_kept⟩
  · exact ⟨{ t with state := TaskHeldForChildren }, rfl, by tasks_kept⟩

theorem awaitChildren_tasks (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    {reason : String} :
    ∃ u, key u = key t ∧ (awaitChildren st ti t mb c ended reason).s.tasks = putTask st.s.tasks ti u := by
  refine ⟨{ t with state := TaskAwaitingChildren }, rfl, ?_⟩
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  tasks_kept

/-- `holdsStart` writes at most the task at its id's index, keeping its key. -/
theorem holdsStart_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) {reason : String}
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (holdsStart st t mb c ended reason).2.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · obtain ⟨u, hu, h⟩ := holdRetro_tasks st (taskIndex st.s.tasks t.id).1 { t with retroHeldMovedBack := mb } _ ended
    rw [h]
    exact Frame.put (hu.trans hk)
  · split
    · obtain ⟨u, hu, h⟩ := awaitChildren_tasks st (taskIndex st.s.tasks t.id).1 t mb c ended (reason := reason)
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
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_tasks, tellEnded_tasks]

/-- `enterReady` writes at most the task at its id's index, keeping its key. -/
theorem enterReady_frame (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks
      (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks,
    tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks, takeMerge_tasks]
  repeat' (first | apply Frame.ite | exact Frame.refl _ _ | exact Frame.put hk)

private theorem prepareDeferredApprovalRerun_frame (st : Stepping) (ti : Nat) (t : Task)
    (hk : key t = key (st.s.tasks.getD ti default)) :
    let out := prepareDeferredApprovalRerun st ti t
    Frame ti st.s.tasks out.2.s.tasks ∧ key out.1 = key t := by
  unfold prepareDeferredApprovalRerun
  simp only [Id.run_pure, Id.run_bind, id_run, id_pure, id_bind, clearAcceptance_keeps_tasks]
  repeat' split
  all_goals first
    | exact ⟨Frame.refl _ _, rfl⟩
    | exact ⟨Frame.put hk, rfl⟩
    | unfold markApprovalRerunUnavailable; split <;> exact ⟨Frame.refl _ _, rfl⟩

private theorem preparedEntry_frame (st : Stepping) (ti : Nat) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hi : (taskIndex st.s.tasks t.id).1 = ti) (hk : key t = key (st.s.tasks.getD ti default)) :
    let out := if step.phase == Merging then prepareDeferredApprovalRerun st ti t else (t, st)
    Frame ti st.s.tasks
      (afterEntry (enterReady out.2 out.1 step claim mb c reason ended false default) out.1 step).s.tasks := by
  intro out
  have hp : Frame ti st.s.tasks out.2.s.tasks ∧ key out.1 = key t := by
    unfold out
    split
    · exact prepareDeferredApprovalRerun_frame _ _ _ hk
    · exact ⟨Frame.refl _ _, rfl⟩
  have hid : out.1.id = t.id := congrArg Prod.fst hp.2
  have hidx : (taskIndex out.2.s.tasks out.1.id).1 = ti := by rw [hid, hp.1.taskIndex, hi]
  have he := enterReady_frame out.2 out.1 step claim mb c reason ended false default
    (by rw [hidx]; exact hp.2.trans (hk.trans hp.1.2.2.symm))
  have ha := afterEntry_frame (enterReady out.2 out.1 step claim mb c reason ended false default) out.1 step
  rw [he.taskIndex, hidx] at ha
  rw [hidx] at he
  exact hp.1.trans (he.trans ha)

/-- `enter` writes at most the task at its id's index, keeping its key. -/
theorem enter_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  let ti := (taskIndex st.s.tasks t.id).1
  let found := (taskIndex st.s.tasks t.id).2
  let before := forgetRunningAgent st t.id
  have hb : before.s.tasks = st.s.tasks := forgetRunningAgent_tasks _ _
  let bound := if found then bindMergePull before ti else before
  let entering := if found then bound.s.tasks.getD ti default else t
  let pre := clearSignOff bound entering
  have hBound : Frame ti st.s.tasks bound.s.tasks := by
    unfold bound
    rw [← hb]
    split
    · exact bindMergePull_frame _ _
    · exact Frame.refl _ _
  have hkey : key entering = key (st.s.tasks.getD ti default) := by
    unfold entering
    split
    · exact hBound.2.2
    · exact hk
  have hid : entering.id = t.id := congrArg Prod.fst (hkey.trans hk.symm)
  have hpre : Frame ti st.s.tasks pre.s.tasks := by
    unfold pre
    rw [clearSignOff_tasks]
    exact hBound
  have hipre : (taskIndex pre.s.tasks entering.id).1 = ti := by
    rw [hid, hpre.taskIndex]
  have h1 := holdsStart_frame pre entering mb c ended (reason := reason)
    (by rw [hipre]; exact hkey.trans hpre.2.2.symm)
  rw [hipre] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, forgetRunningAgent_tasks]
  generalize holdsStart pre entering mb c ended reason = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have h2 := hpre.trans h1
  have hi : taskIndex st2.s.tasks entering.id = taskIndex st.s.tasks t.id := by rw [hid, h2.taskIndex]
  have hself := taskIndex_getD_self st2.s.tasks entering.id
  rw [hi] at hself ⊢
  split
  · rw [rememberHeldRetroAgent_tasks]; exact h2
  · apply h2.trans
    split
    · apply Frame.of_eq
      simp only [tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          rw [hself]
          exact Frame.put rfl
      · exact preparedEntry_frame _ _ _ _ _ _ _ _ _ hself rfl

/-! ### Completing a stale step in place -/

def passedRerun (st : Stepping) (ti : Nat) : Task :=
  let t := st.s.tasks.getD ti default
  let rest := t.reruns.drop 1
  { t with reruns := rest, rerunWhy := if rest.isEmpty then "" else t.rerunWhy }

def rerunResult (w : StepRecord) : StepRecord :=
  if w.result == "" then { w with result := ResultPassed } else w

def rerunEnded (st : Stepping) (ti : Nat) (w : StepRecord) : Stepping :=
  let task := passedRerun st ti
  (emit (forgetRunningAgent { st with s.tasks := putTask st.s.tasks ti task } task.id)
    { (default : Effect) with kind := EffectEndStep, step := rerunResult w }).2

def rerunTakes (st : Stepping) (ti : Nat) (w : StepRecord) : Bool :=
  (stepAt (passedRerun st ti) (passedRerun st ti).«at»).2 && takesMergeNow (rerunEnded st ti w).s (passedRerun st ti)

theorem rerunPassed_eq (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    rerunPassed st ti place w =
      if ((st.s.tasks.getD ti default).reruns.head? != some place) = true then st
      else if rerunTakes st ti w = true then
        takeMerge (rerunEnded st ti w) (passedRerun st ti) (stepAt (passedRerun st ti) (passedRerun st ti).«at»).1
          (claimOf (rerunEnded st ti w).s (passedRerun st ti) (passedRerun st ti).«at») default
      else tellMerger (oweRerun (rerunEnded st ti w) ti (passedRerun st ti).rerunWhy) ti := by
  unfold rerunPassed rerunTakes rerunEnded passedRerun rerunResult
  rfl

theorem rerunEnded_tasks (st : Stepping) (ti : Nat) (w : StepRecord) :
    (rerunEnded st ti w).s.tasks = putTask st.s.tasks ti (passedRerun st ti) := by
  unfold rerunEnded
  simp only [emit_tasks, forgetRunningAgent_tasks]

theorem rerunPassed_lt {st : Stepping} {ti : Nat} {place : Int64}
    (h : ¬ ((st.s.tasks.getD ti default).reruns.head? != some place) = true) : ti < st.s.tasks.length := by
  refine Classical.byContradiction fun hge => h ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rfl

theorem rerunPassed_tasks (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    (rerunPassed st ti place w).s.tasks = st.s.tasks ∨
      Frame ti (putTask st.s.tasks ti (passedRerun st ti)) (rerunPassed st ti place w).s.tasks ∨
      (rerunTakes st ti w = true ∧ ti < st.s.tasks.length ∧
        (rerunPassed st ti place w).s.tasks = putTask (putTask st.s.tasks ti (passedRerun st ti))
          (taskIndex (putTask st.s.tasks ti (passedRerun st ti)) (passedRerun st ti).id).1
          { passedRerun st ti with state := TaskVerifying }) := by
  rw [rerunPassed_eq]
  split
  · exact Or.inl rfl
  · rename_i hn
    split
    · rename_i ht
      refine Or.inr (Or.inr ⟨ht, rerunPassed_lt hn, ?_⟩)
      rw [takeMerge_tasks, rerunEnded_tasks]
    · have hf := tellMerger_frame (oweRerun (rerunEnded st ti w) ti (passedRerun st ti).rerunWhy) ti
      rw [oweRerun_tasks, rerunEnded_tasks] at hf
      exact Or.inr (Or.inl hf)

private theorem round_put_self (tasks : List Task) (ti : Nat) (t : Task)
    (h : t.round = (tasks.getD ti default).round) :
    ((putTask tasks ti t).getD ti default).round = (tasks.getD ti default).round := by
  unfold putTask
  by_cases hi : ti < tasks.length
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
    exact h
  · rw [List.set_eq_of_length_le (Nat.le_of_not_lt hi)]

private theorem bindMergePull_round (st : Stepping) (ti : Nat) :
    ((bindMergePull st ti).s.tasks.getD ti default).round = (st.s.tasks.getD ti default).round := by
  unfold bindMergePull
  split
  · rfl
  · exact round_put_self _ _ _ rfl

private theorem rerunAgain_round (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (fresh : Bool) :
    ((rerunAgain st ti why stale fresh).s.tasks.getD ti default).round = (st.s.tasks.getD ti default).round := by
  have hc : (if fresh then clearAcceptance (bindMergePull st ti) ((bindMergePull st ti).s.tasks.getD ti default) stale
      else bindMergePull st ti).s.tasks = (bindMergePull st ti).s.tasks := by
    rw [ite_s_tasks, clearAcceptance_keeps_tasks, ite_self]
  unfold rerunAgain
  simp only [ite_s_tasks, oweRerun_tasks, ite_self, supersedeReruns_tasks, hc]
  exact (round_put_self _ _ _ rfl).trans (bindMergePull_round st ti)

private theorem carryLegacyApproval_round (st : Stepping) (ti : Nat) (head : String) (discarded : Bool) :
    ((carryLegacyApproval st ti head discarded).s.tasks.getD ti default).round =
      (st.s.tasks.getD ti default).round := by
  unfold carryLegacyApproval
  simp only [Id.run_pure, Id.run_bind, id_run, id_pure, id_bind]
  generalize legacyReviewPlace (st.s.tasks.getD ti default) (mergePlace (st.s.tasks.getD ti default)) = p
  obtain ⟨place, eligible⟩ := p
  dsimp only
  repeat' split
  all_goals first
    | rfl
    | exact rerunAgain_round _ _ _ _ _
    | unfold markApprovalRerunUnavailable; split <;> rfl

private theorem tellMerger_round (st : Stepping) (ti : Nat) :
    ((tellMerger st ti).s.tasks.getD ti default).round = (st.s.tasks.getD ti default).round := by
  unfold tellMerger
  rw [tellMergerApproval_tasks]
  unfold checkMergerApproval discardUnbackedApproval
  dsimp only
  repeat' split
  all_goals first | rfl | exact carryLegacyApproval_round _ _ _ _

theorem rerunPassed_round (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    ((rerunPassed st ti place w).s.tasks.getD ti default).round = (st.s.tasks.getD ti default).round := by
  rw [rerunPassed_eq]
  split
  · rfl
  · split
    · rw [takeMerge_tasks, rerunEnded_tasks]
      generalize (taskIndex (putTask st.s.tasks ti (passedRerun st ti)) (passedRerun st ti).id).1 = k
      by_cases hk : k = ti
      · subst k
        exact (round_put_self _ _ _ (round_put_self _ _ _ rfl).symm).trans (round_put_self _ _ _ rfl)
      · simp only [putTask]
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hk, ← List.getD_eq_getElem?_getD]
        exact round_put_self _ _ _ rfl
    · rw [tellMerger_round, oweRerun_tasks, rerunEnded_tasks]
      exact round_put_self _ _ _ rfl

end Workflow.Rows
