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

/-- The id of a task of the list finds a task of the list with that id. -/
theorem taskIndex_found_id {l : List Task} {i : Nat} (hi : i < l.length) :
    (taskIndex l (l.getD i default).id).1 < l.length ∧
      (l.getD (taskIndex l (l.getD i default).id).1 default).id = (l.getD i default).id := by
  have hget : l.getD i default = l[i] := by simp [List.getD_eq_getElem?_getD, hi]
  have hmem : (l.getD i default).id ∈ l.map (·.id) :=
    List.mem_map.mpr ⟨_, by rw [hget]; exact List.getElem_mem hi, rfl⟩
  cases hf : firstIndex (l.getD i default).id (l.map (·.id)) with
  | none => exact absurd hmem (firstIndex_none hf)
  | some k =>
    have hk : (taskIndex l (l.getD i default).id).1 = k := by rw [taskIndex_eq, hf]; rfl
    rw [hk]
    have hg := firstIndex_some_get hf
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    have hkl : k < l.length := (List.getElem?_eq_some_iff.mp hu).1
    refine ⟨hkl, ?_⟩
    rw [List.getD_eq_getElem?_getD, hu, Option.getD_some]
    exact hid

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

theorem forgetRunningAgent_effects (st : Stepping) (task : String) :
    (forgetRunningAgent st task).effects = st.effects := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem forgetRunningAgent_pullRequest (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.pullRequest = st.s.pullRequest := by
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

theorem withdrawAgentWaits_tasks (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (withdrawAgentWaits st which by_).s.tasks = st.s.tasks := by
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

theorem awaitChildren_tasks (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) :
    ∃ u, key u = key t ∧ (awaitChildren st ti t mb c reason ended).s.tasks = putTask st.s.tasks ti u := by
  refine ⟨{ t with state := TaskAwaitingChildren }, rfl, ?_⟩
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  tasks_kept

/-- Sending a merge or hold message does not write the task table. -/
theorem tellMergerApproval_tasks (st : Stepping) (ti : Nat) : (tellMergerApproval st ti).s.tasks = st.s.tasks := by
  unfold tellMergerApproval
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals rfl

/-- S3: the rerun of a stale step keeps every task as it stood. -/
theorem oweRerun_tasks (st : Stepping) (ti : Nat) (why : String) : (oweRerun st ti why).s.tasks = st.s.tasks := by
  unfold oweRerun
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- S3: the withdrawal of a reset's unrun rerun starts writes no task. -/
theorem supersedeReruns_tasks (st : Stepping) (t : Task) : (supersedeReruns st t).s.tasks = st.s.tasks := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  show (withdrawAgentWaits _ _ _).s.tasks = _
  rw [withdrawAgentWaits_tasks]
  refine forIn_inv (β := Stepping) _ _ _ (fun p => p.s.tasks = st.s.tasks) rfl ?_
  intro _ p hp
  repeat' split
  all_goals first | exact (mootOwed_tasks _ _ _).trans hp | exact hp

/-- S3: a reset's rerun writes the reruns of the task at `ti` alone. -/
theorem rerunAgain_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (rerunAgain st ti why stale newCommit).s.tasks =
      putTask st.s.tasks ti { st.s.tasks.getD ti default with
        reruns := joinReruns (st.s.tasks.getD ti default) stale } := by
  unfold rerunAgain
  simp only [ite_s_tasks, oweRerun_tasks, ite_self]
  exact congrArg (putTask · ti _) (supersedeReruns_tasks _ _)

private theorem markApprovalRerunUnavailable_tasks (st : Stepping) :
    (markApprovalRerunUnavailable st).s.tasks = st.s.tasks := by
  unfold markApprovalRerunUnavailable
  split <;> rfl

private theorem carryLegacyApproval_tasks_noSite (st : Stepping) (ti : Nat) (head : String) (discarded : Bool)
    (h : legacyReviewPlace (st.s.tasks.getD ti default) (mergePlace (st.s.tasks.getD ti default)) = (0, false)) :
    (carryLegacyApproval st ti head discarded).s.tasks = st.s.tasks := by
  unfold carryLegacyApproval
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, h, beq_self_eq_true, Bool.true_or, ↓reduceIte]
  split <;> rfl

/-- Approval recovery either keeps the task table or queues the selected reviewer in line order. -/
theorem carryLegacyApproval_tasks (st : Stepping) (ti : Nat) (head : String) (discarded : Bool) :
    let task := st.s.tasks.getD ti default
    let out := (carryLegacyApproval st ti head discarded).s.tasks
    out = st.s.tasks ∨ out = putTask st.s.tasks ti { task with reruns := joinReruns task [rolePlace task Reviewer] } := by
  dsimp only
  let t := st.s.tasks.getD ti default
  cases h : !isStepPlace t (rolePlace t Reviewer) || rolePlace t Reviewer >= t.«at»
  · have hp : legacyReviewPlace t (mergePlace t) =
        (rolePlace t Reviewer, rolePlace t Reviewer < mergePlace t && typedStaleStep (stepAt t (rolePlace t Reviewer)).1 false) := by
      simp only [legacyReviewPlace, h, Bool.false_eq_true, ↓reduceIte]
    unfold carryLegacyApproval
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, hp]
    split
    · exact Or.inl rfl
    split
    · exact Or.inl rfl
    split
    · exact Or.inl (markApprovalRerunUnavailable_tasks _)
    split
    · exact Or.inl rfl
    split
    · exact Or.inl rfl
    split
    · exact Or.inl rfl
    split
    · right
      have hplace : (legacyReviewPlace (st.s.tasks.getD ti default) (mergePlace (st.s.tasks.getD ti default))).1 =
          rolePlace (st.s.tasks.getD ti default) Reviewer := congrArg Prod.fst hp
      rw [hplace]
      let reset := { st with s.pullRequest.resetWhy := missingPriorApproval }
      change (rerunAgain reset ti missingPriorApproval [rolePlace t Reviewer] false).s.tasks =
        putTask st.s.tasks ti { t with reruns := joinReruns t [rolePlace t Reviewer] }
      exact rerunAgain_tasks reset ti missingPriorApproval [rolePlace t Reviewer] false
    · exact Or.inl rfl
  · apply Or.inl
    apply carryLegacyApproval_tasks_noSite
    change legacyReviewPlace t (mergePlace t) = (0, false)
    simp only [legacyReviewPlace, h, ↓reduceIte]

theorem discardUnbackedApproval_tasks (st : Stepping) (task : Task) :
    (discardUnbackedApproval st task).2.s.tasks = st.s.tasks := by
  simp only [discardUnbackedApproval]
  split <;> rfl

theorem checkMergerApproval_tasks (st : Stepping) (ti : Nat) :
    let task := st.s.tasks.getD ti default
    let out := (checkMergerApproval st ti).2.s.tasks
    out = st.s.tasks ∨ out = putTask st.s.tasks ti { task with reruns := joinReruns task [rolePlace task Reviewer] } := by
  unfold checkMergerApproval
  dsimp only
  split
  · generalize hd : discardUnbackedApproval st (st.s.tasks.getD ti default) = d
    obtain ⟨discarded, checked⟩ := d
    have ht := discardUnbackedApproval_tasks st (st.s.tasks.getD ti default)
    rw [hd] at ht
    cases discarded
    · exact Or.inl ht
    · have h := carryLegacyApproval_tasks checked ti st.s.pullRequest.head true
      rw [ht] at h
      exact h
  · exact Or.inl rfl

/-- The merger notification may also queue an unbacked approval's review; no other task field changes. -/
theorem tellMerger_tasks (st : Stepping) (ti : Nat) :
    let task := st.s.tasks.getD ti default
    let out := (tellMerger st ti).s.tasks
    out = st.s.tasks ∨ out = putTask st.s.tasks ti { task with reruns := joinReruns task [rolePlace task Reviewer] } := by
  unfold tellMerger
  rw [tellMergerApproval_tasks]
  exact checkMergerApproval_tasks st ti

/-- The notification cannot queue a review for a task that is not at its merge. -/
theorem tellMerger_tasks_off_merge (st : Stepping) (ti : Nat)
    (h : standing (st.s.tasks.getD ti default) ≠ Merging) : (tellMerger st ti).s.tasks = st.s.tasks := by
  rw [tellMerger, tellMergerApproval_tasks]
  simp only [checkMergerApproval, beq_eq_false_iff_ne.mpr h, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

theorem carryLegacyApproval_changed_site (st : Stepping) (ti : Nat) (head : String) (discarded : Bool)
    (changed : (carryLegacyApproval st ti head discarded).s.tasks ≠ st.s.tasks) :
    let t := st.s.tasks.getD ti default
    isStepPlace t (rolePlace t Reviewer) = true ∧ rolePlace t Reviewer < t.«at» := by
  dsimp only
  let t := st.s.tasks.getD ti default
  cases h : !isStepPlace t (rolePlace t Reviewer) || rolePlace t Reviewer >= t.«at»
  · obtain ⟨hstep, hbefore⟩ := Bool.or_eq_false_iff.mp h
    change isStepPlace t (rolePlace t Reviewer) = true ∧ rolePlace t Reviewer < t.«at»
    have hn : ¬ t.«at» ≤ rolePlace t Reviewer := of_decide_eq_false hbefore
    exact ⟨by simpa only [Bool.not_eq_false'] using hstep, Int64.not_le.mp hn⟩
  · apply (changed (carryLegacyApproval_tasks_noSite st ti head discarded ?_)).elim
    change legacyReviewPlace t (mergePlace t) = (0, false)
    simp only [legacyReviewPlace, h, ↓reduceIte]

theorem checkMergerApproval_changed_site (st : Stepping) (ti : Nat)
    (changed : (checkMergerApproval st ti).2.s.tasks ≠ st.s.tasks) :
    let t := st.s.tasks.getD ti default
    standing t = Merging ∧ isStepPlace t (rolePlace t Reviewer) = true ∧ rolePlace t Reviewer < t.«at» := by
  dsimp only
  unfold checkMergerApproval at changed
  dsimp only at changed
  split at changed
  · rename_i hmerge
    simp only [Bool.and_eq_true, beq_iff_eq] at hmerge
    have hphase := hmerge.1
    generalize hd : discardUnbackedApproval st (st.s.tasks.getD ti default) = d at changed
    obtain ⟨discarded, x⟩ := d
    have ht := discardUnbackedApproval_tasks st (st.s.tasks.getD ti default)
    rw [hd] at ht
    cases discarded
    · exact (changed ht).elim
    · have hx : (carryLegacyApproval x ti st.s.pullRequest.head true).s.tasks ≠ x.s.tasks :=
        fun he => changed (he.trans ht)
      have hp := carryLegacyApproval_changed_site x ti st.s.pullRequest.head true hx
      dsimp only at hp
      rw [ht] at hp
      exact ⟨hphase, hp⟩
  · exact (changed rfl).elim

theorem tellMerger_changed_site (st : Stepping) (ti : Nat)
    (changed : (tellMerger st ti).s.tasks ≠ st.s.tasks) :
    let t := st.s.tasks.getD ti default
    standing t = Merging ∧ isStepPlace t (rolePlace t Reviewer) = true ∧ rolePlace t Reviewer < t.«at» := by
  unfold tellMerger at changed
  rw [tellMergerApproval_tasks] at changed
  exact checkMergerApproval_changed_site st ti changed

theorem afterEntry_changed_site (st : Stepping) (t : Task) (step : LineStep)
    (changed : (afterEntry st t step).s.tasks ≠ st.s.tasks) :
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    standing u = Merging ∧ isStepPlace u (rolePlace u Reviewer) = true ∧ rolePlace u Reviewer < u.«at» := by
  unfold afterEntry at changed
  dsimp only at changed ⊢
  split at changed
  · exact (changed rfl).elim
  · split at changed
    · have hw : ∀ ti, (oweRerun st ti st.s.pullRequest.resetWhy).s.tasks = st.s.tasks := fun _ => oweRerun_tasks _ _ _
      have hh := tellMerger_changed_site (oweRerun st _ st.s.pullRequest.resetWhy) _
        (fun he => changed (he.trans (hw _)))
      simpa only [hw] using hh
    · split at changed
      · rw [tellMergerApproval_tasks] at changed
        exact checkMergerApproval_changed_site _ _ changed
      · exact checkMergerApproval_changed_site _ _ changed

/-- Entering a merge can queue its reviewer but does not change any other task field. -/
theorem afterEntry_tasks (st : Stepping) (t : Task) (step : LineStep) :
    let ti := (taskIndex st.s.tasks t.id).1
    let task := st.s.tasks.getD ti default
    let out := (afterEntry st t step).s.tasks
    out = st.s.tasks ∨ out = putTask st.s.tasks ti { task with reruns := joinReruns task [rolePlace task Reviewer] } := by
  unfold afterEntry
  dsimp only
  split
  · exact Or.inl rfl
  · split
    · simpa only [oweRerun_tasks] using tellMerger_tasks (oweRerun st _ st.s.pullRequest.resetWhy) _
    · split
      · rw [tellMergerApproval_tasks]
        exact checkMergerApproval_tasks st _
      · exact checkMergerApproval_tasks st _

theorem afterEntry_frame (st : Stepping) (t : Task) (step : LineStep) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (afterEntry st t step).s.tasks := by
  rcases afterEntry_tasks st t step with h | h
  · exact Frame.of_eq h
  · rw [h]
    exact Frame.put rfl

/-- S3: a reset writes the reruns of the task at `ti` alone, where the approval read yes and the task stood at its merge
(Go 095e77b9); anywhere else it writes no task. -/
theorem resetApproval_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (resetApproval st ti why stale newCommit).s.tasks = st.s.tasks ∨
      (resetApproval st ti why stale newCommit).s.tasks =
        putTask st.s.tasks ti { st.s.tasks.getD ti default with
          reruns := joinReruns (st.s.tasks.getD ti default) stale } := by
  unfold resetApproval
  split
  · exact Or.inl rfl
  · dsimp only
    split
    · exact Or.inr (rerunAgain_tasks _ _ _ _ _)
    · exact Or.inl rfl

/-- S3 (Go 095e77b9): where the approval reads yes and the task at `ti` stands at its merge, a reset clears the approval
(since c2101c3a `Approval{}`, its approved head with it) and runs the stale steps again (`rerunAgain`). -/
theorem resetApproval_merging {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hyes : st.s.pullRequest.approval.yes = true) (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    resetApproval st ti why stale newCommit =
      rerunAgain { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := why } ti why stale
        newCommit := by
  have hc : (standing (st.s.tasks.getD ti default) == Merging) = true := beq_iff_eq.mpr hstand
  unfold resetApproval
  simp only [hyes, hc, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3 (Go 095e77b9): where the task at `ti` does not stand at its merge, a reset writes the approval (since c2101c3a
`Approval{}`) and why it reset alone: it joins no reruns and owes nothing. -/
theorem resetApproval_off {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hstand : standing (st.s.tasks.getD ti default) ≠ Merging) :
    resetApproval st ti why stale newCommit = st ∨
      resetApproval st ti why stale newCommit =
        { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := why } := by
  have hc : (standing (st.s.tasks.getD ti default) == Merging) = false := by simpa using hstand
  cases hy : st.s.pullRequest.approval.yes
  · left
    unfold resetApproval
    simp only [hy, Bool.not_false, ↓reduceIte]
  · right
    unfold resetApproval
    simp only [hy, hc, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3: what follows an entry at a step that is no merge changes nothing. -/
theorem afterEntry_of_ne (st : Stepping) (t : Task) (step : LineStep) (h : step.phase ≠ Merging) :
    afterEntry st t step = st := by
  have h' : (step.phase != Merging) = true := bne_iff_ne.mpr h
  simp only [afterEntry, h', ↓reduceIte]

/-- `holdsStart` writes at most the task at its id's index, keeping its key. -/
theorem holdsStart_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (holdsStart st t mb c reason ended).2.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · obtain ⟨u, hu, h⟩ := holdRetro_tasks st (taskIndex st.s.tasks t.id).1 t _ ended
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
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_tasks, tellEnded_tasks]

/-! ### A stale step's pass at the merge (`rerunPassed`), by its three exits (CoreDeletions-2's bc1627a4) -/

/-- The task a stale step's pass at the merge writes at `ti`: its reruns but the first. -/
def passedRerun (st : Stepping) (ti : Nat) : Task :=
  { st.s.tasks.getD ti default with reruns := (st.s.tasks.getD ti default).reruns.drop 1 }

/-- The stepping a stale step's pass leaves before its last line: the task written (`passedRerun`), its running agent
forgotten, its run ended passed. -/
def rerunEnded (st : Stepping) (ti : Nat) (w : StepRecord) : Stepping :=
  (emit (forgetRunningAgent { st with s.tasks := putTask st.s.tasks ti (passedRerun st ti) } (passedRerun st ti).id)
    { (default : Effect) with kind := EffectEndStep, step := { w with result := ResultPassed } }).2

/-- The pass takes the merge already made (bc1627a4): the task's place is a step of its line and `takesMergeNow` (its own
pull request merged to main, no close held, no rerun left). -/
def rerunTakes (st : Stepping) (ti : Nat) (w : StepRecord) : Bool :=
  (stepAt (passedRerun st ti) (passedRerun st ti).«at»).2 && takesMergeNow (rerunEnded st ti w).s (passedRerun st ti)

theorem rerunPassed_eq (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    rerunPassed st ti place w =
      if ((st.s.tasks.getD ti default).reruns.head? != some place) = true then st
      else if rerunTakes st ti w = true then
        takeMerge (rerunEnded st ti w) (passedRerun st ti) (stepAt (passedRerun st ti) (passedRerun st ti).«at»).1
          (claimOf (rerunEnded st ti w).s (passedRerun st ti) (passedRerun st ti).«at») default
      else tellMerger (oweRerun (rerunEnded st ti w) ti (rerunEnded st ti w).s.pullRequest.resetWhy) ti := by
  unfold rerunPassed rerunTakes rerunEnded passedRerun
  rfl

theorem rerunEnded_tasks (st : Stepping) (ti : Nat) (w : StepRecord) :
    (rerunEnded st ti w).s.tasks = putTask st.s.tasks ti (passedRerun st ti) := by
  unfold rerunEnded
  simp only [emit_tasks, forgetRunningAgent_tasks]

theorem rerunTakes_reruns {st : Stepping} {ti : Nat} {w : StepRecord} (h : rerunTakes st ti w = true) :
    (passedRerun st ti).reruns = [] := by
  unfold rerunTakes takesMergeNow at h
  simp only [Bool.and_eq_true, List.isEmpty_iff] at h
  exact h.2.2

theorem rerunTakes_onMain {st : Stepping} {ti : Nat} {w : StepRecord} (h : rerunTakes st ti w = true) :
    onMainByOwnPullRequest (passedRerun st ti) = true := by
  unfold rerunTakes takesMergeNow takesMergeAtMove at h
  simp only [Bool.and_eq_true] at h
  exact h.2.1.1

/-- A stale step that passes is the first of the reruns of a task of the list. -/
theorem rerunPassed_lt {st : Stepping} {ti : Nat} {place : Int64}
    (h : ¬ ((st.s.tasks.getD ti default).reruns.head? != some place) = true) : ti < st.s.tasks.length := by
  refine Classical.byContradiction fun hge => h ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rfl

/-- A stale step's pass may also discover that the merger still needs a completion-backed review. -/
theorem rerunPassed_tasks (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    (rerunPassed st ti place w).s.tasks = st.s.tasks ∨
      (rerunPassed st ti place w).s.tasks = putTask st.s.tasks ti (passedRerun st ti) ∨
      (rerunTakes st ti w = true ∧ ti < st.s.tasks.length ∧
        (rerunPassed st ti place w).s.tasks = putTask (putTask st.s.tasks ti (passedRerun st ti))
          (taskIndex (putTask st.s.tasks ti (passedRerun st ti)) (passedRerun st ti).id).1
          { passedRerun st ti with state := TaskVerifying }) ∨
      ((st.s.tasks.getD ti default).reruns.head? = some place ∧
        (rerunPassed st ti place w).s.tasks = putTask st.s.tasks ti
          { passedRerun st ti with reruns := joinReruns (passedRerun st ti) [rolePlace (passedRerun st ti) Reviewer] }) := by
  rw [rerunPassed_eq]
  split
  · exact Or.inl rfl
  · rename_i hh
    split
    · rename_i ht
      refine Or.inr (Or.inr (Or.inl ⟨ht, rerunPassed_lt hh, ?_⟩))
      rw [takeMerge_tasks, rerunEnded_tasks]
    · have hti := rerunPassed_lt hh
      have hget : (putTask st.s.tasks ti (passedRerun st ti)).getD ti default = passedRerun st ti := by
        simp [putTask, List.getD_eq_getElem?_getD, hti]
      rcases tellMerger_tasks (oweRerun (rerunEnded st ti w) ti (rerunEnded st ti w).s.pullRequest.resetWhy) ti with h | h
      · rw [oweRerun_tasks, rerunEnded_tasks] at h
        exact Or.inr (Or.inl h)
      · rw [oweRerun_tasks, rerunEnded_tasks, hget] at h
        refine Or.inr (Or.inr (Or.inr ⟨?_, ?_⟩))
        · exact bne_eq_false_iff_eq.mp (Bool.eq_false_iff.mpr hh)
        · simpa only [putTask, List.set_set] using h

/-- Where the pass takes the merge, the task at `ti` afterwards owes no rerun, whichever index the take wrote. -/
theorem reruns_take {st : Stepping} {ti : Nat} {w : StepRecord} (h : rerunTakes st ti w = true)
    (hlt : ti < st.s.tasks.length) (k : Nat) :
    ((putTask (putTask st.s.tasks ti (passedRerun st ti)) k
      { passedRerun st ti with state := TaskVerifying }).getD ti default).reruns = [] := by
  have hr := rerunTakes_reruns h
  have hl : ti < (putTask st.s.tasks ti (passedRerun st ti)).length := by
    simp only [putTask, List.length_set]; exact hlt
  by_cases hk : k = ti
  · subst hk
    have hU : ((st.s.tasks.set k (passedRerun st k)).set k { passedRerun st k with state := TaskVerifying }).getD k
        default = { passedRerun st k with state := TaskVerifying } := by
      rw [List.set_set]
      simp [List.getD_eq_getElem?_getD, hlt]
    simp only [putTask]
    rw [hU]
    exact hr
  · have hP : (putTask st.s.tasks ti (passedRerun st ti)).getD ti default = passedRerun st ti := by
      simp only [putTask] at hl ⊢
      simp [List.getD_eq_getElem?_getD, hlt]
    rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne hk, ← List.getD_eq_getElem?_getD, hP]
    exact hr

/-! ### The start of the carried reruns (`oweCarriedReruns`, ee7c1f79) -/

/-- What every start of a stale step at the merge keeps (`oweRerun`), the settle's pass of the carried reruns keeps. -/
theorem oweCarriedReruns_induct {P : Stepping → Prop} (st : Stepping) (h : P st)
    (hstep : ∀ x ti why, P x → P (oweRerun x ti why)) : P (oweCarriedReruns st) := by
  unfold oweCarriedReruns
  generalize List.range st.s.tasks.length = l
  induction l generalizing st with
  | nil => exact h
  | cons ti l ih =>
    refine ih _ ?_
    unfold oweCarriedRerun
    dsimp only
    split
    · exact h
    · split
      · exact h
      · exact hstep _ _ _ h

theorem oweCarriedReruns_tasks (st : Stepping) : (oweCarriedReruns st).s.tasks = st.s.tasks :=
  oweCarriedReruns_induct (P := fun x => x.s.tasks = st.s.tasks) st rfl
    (fun x ti why hx => (oweRerun_tasks x ti why).trans hx)

/-- Where no task stands at its merge with reruns, the start of the carried reruns changes nothing. -/
theorem oweCarriedReruns_of_none (st : Stepping)
    (h : ∀ t ∈ st.s.tasks, t.reruns = [] ∨ standing t ≠ Merging) : oweCarriedReruns st = st := by
  have hg : ∀ ti, (st.s.tasks.getD ti default).reruns = [] ∨ standing (st.s.tasks.getD ti default) ≠ Merging := by
    intro ti
    by_cases hti : ti < st.s.tasks.length
    · exact h _ (by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti]; exact List.getElem_mem hti)
    · left
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
      rfl
  have hstep : ∀ ti, oweCarriedRerun st ti = st := by
    intro ti
    unfold oweCarriedRerun
    dsimp only
    rcases hg ti with hr | hs
    · rw [hr]
      rfl
    · split
      · rfl
      · rw [if_pos (by rw [Bool.or_eq_true, bne_iff_ne]; exact Or.inl hs)]
  unfold oweCarriedReruns
  generalize List.range st.s.tasks.length = l
  induction l with
  | nil => rfl
  | cons ti l ih =>
    rw [List.foldl_cons, hstep ti]
    exact ih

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

private theorem prepareDeferredApprovalRerun_frame (st : Stepping) (i : Nat) :
    let t := st.s.tasks.getD i default
    let p := prepareDeferredApprovalRerun st i t
    key p.1 = key t ∧ Frame i st.s.tasks p.2.s.tasks := by
  unfold prepareDeferredApprovalRerun
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact ⟨rfl, Frame.refl _ _⟩
  split
  · exact ⟨rfl, Frame.refl _ _⟩
  split
  · exact ⟨rfl, Frame.of_eq (markApprovalRerunUnavailable_tasks _)⟩
  · exact ⟨rfl, Frame.put rfl⟩

/-- `enter` writes at most the task at its id's index, keeping its key. -/
theorem enter_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  have h1 := holdsStart_frame (forgetRunningAgent st t.id) t mb c reason ended
    (by rw [forgetRunningAgent_tasks]; exact hk)
  rw [forgetRunningAgent_tasks] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c reason ended = p at h1 ⊢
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
    · apply Frame.of_eq
      simp only [tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          rw [hself]
          exact Frame.put rfl
      · let i := (taskIndex st.s.tasks t.id).1
        let u := st2.s.tasks.getD i default
        let line := (stepAt u u.«at»).1
        let claim := claimOf st2.s u u.«at»
        let p := if line.phase == Merging then prepareDeferredApprovalRerun st2 i u else (u, st2)
        have hp : key p.1 = key u ∧ Frame i st2.s.tasks p.2.s.tasks := by
          unfold p
          split
          · exact prepareDeferredApprovalRerun_frame st2 i
          · exact ⟨rfl, Frame.refl _ _⟩
        have hid : p.1.id = u.id := congrArg Prod.fst hp.1
        have hindex : (taskIndex p.2.s.tasks p.1.id).1 = i := by
          rw [hid, hp.2.taskIndex]
          exact hself
        have hkey : key p.1 = key (p.2.s.tasks.getD (taskIndex p.2.s.tasks p.1.id).1 default) := by
          rw [hindex]
          exact hp.1.trans (hp.2.key_eq i).symm
        let ready := enterReady p.2 p.1 line claim mb c reason ended false default
        have hready : Frame i p.2.s.tasks ready.s.tasks := by
          simpa only [hindex] using enterReady_frame p.2 p.1 line claim mb c reason ended false default hkey
        have hpost := afterEntry_frame ready p.1 line
        rw [hready.taskIndex, hindex] at hpost
        change Frame i st2.s.tasks (afterEntry ready p.1 line).s.tasks
        exact hp.2.trans (hready.trans hpost)

end Workflow.Rows
