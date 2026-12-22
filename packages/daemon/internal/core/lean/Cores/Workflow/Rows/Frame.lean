import Cores.Workflow.Step

/-!
# What entering a task writes of the tasks

The proofs of the design rows (`Rows/*.lean`) read a task after a move enters it. `enter`, and each
function it calls, writes the list of tasks only at the index of the task it enters (`taskIndex` of
its id), and there keeps the task's id, place, count of returns and line (`key`): it changes only the
task's state, its wait, its told retro holds, and, at its merge, its merge's binding and its reruns
(S3's Go 08819779 and a0b5c07f). `enter_frame` says so.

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

/-- S3: telling the merger writes no task. -/
theorem tellMerger_tasks (st : Stepping) (ti : Nat) : (tellMerger st ti).s.tasks = st.s.tasks := by
  unfold tellMerger
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals rfl

/-- S3: the rerun of a stale step keeps every task as it stood. Since 08819779 the start reads why the task's reruns are
owed from the task (`Task.rerunWhy`), so `oweRerun` takes no reason. -/
theorem oweRerun_tasks (st : Stepping) (ti : Nat) : (oweRerun st ti).s.tasks = st.s.tasks := by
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

/-- The tasks `bindMergePull` leaves (Go `bindMergePull`, `core/workflow/approval.go:286-294` at 08819779): the task at
`ti`, standing at its merge and bound to no pull request, bound to its own open one (`boundToOwn`). -/
def boundTasks (ts : List Task) (ti : Nat) : List Task :=
  let t := ts.getD ti default
  if t.mergePull != 0 || t.pullNumber == 0 || t.pullState != PullRequestOpen || standing t != Merging then ts
  else putTask ts ti (boundToOwn t)

theorem bindMergePull_tasks (st : Stepping) (ti : Nat) : (bindMergePull st ti).s.tasks = boundTasks st.s.tasks ti := by
  unfold bindMergePull boundTasks
  dsimp only
  exact ite_s_tasks _ _

/-- 08819779: the bind of a task's merge to its own pull request writes at most that task, keeping its key. -/
theorem bindMergePull_frame (st : Stepping) (ti : Nat) : Frame ti st.s.tasks (bindMergePull st ti).s.tasks := by
  rw [bindMergePull_tasks]
  unfold boundTasks
  dsimp only
  split
  · exact Frame.refl _ _
  · exact Frame.put rfl

/-- The task `bindReruns` writes at `ti` (Go `bindReruns`, `core/workflow/approval.go:267-284` at 08819779): `t` with
its reruns joined with `stale`, owed for `why`, or none and no reason for them where the join is empty
(`withoutReruns`). -/
def reranTask (t : Task) (why : String) (stale : List Int64) : Task :=
  if (joinReruns t stale).isEmpty then withoutReruns t
  else { withoutReruns t with reruns := joinReruns t stale, rerunWhy := why }

theorem key_reranTask (t : Task) (why : String) (stale : List Int64) : key (reranTask t why stale) = key t := by
  unfold reranTask
  split <;> rfl

theorem reranTask_id (t : Task) (why : String) (stale : List Int64) : (reranTask t why stale).id = t.id := by
  unfold reranTask
  split <;> rfl

theorem reranTask_state (t : Task) (why : String) (stale : List Int64) : (reranTask t why stale).state = t.state := by
  unfold reranTask
  split <;> rfl

/-- 08819779: the join of a reset's stale steps writes the task at `ti` alone (`reranTask`): the withdrawal of the
reruns' unrun starts and the start of the first write no task. -/
theorem bindReruns_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (bindReruns st ti why stale newCommit).s.tasks =
      putTask st.s.tasks ti (reranTask (st.s.tasks.getD ti default) why stale) := by
  unfold bindReruns
  simp only [ite_s_tasks, oweRerun_tasks, ite_self, supersedeReruns_tasks]
  all_goals rfl

theorem bindReruns_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    Frame ti st.s.tasks (bindReruns st ti why stale newCommit).s.tasks := by
  rw [bindReruns_tasks]
  exact Frame.put (key_reranTask _ _ _)

/-- S3: a reset's rerun writes the task at `ti` alone: since 08819779 its merge bound to its own pull request where it
was bound to none (`boundTasks`), then its reruns joined with `stale` and owed for `why` (`reranTask`). Restated from
the reruns joined alone (`Faults/ResetBindsNoMerge.lean`'s `old_rerunAgain_tasks_false`). -/
theorem rerunAgain_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (rerunAgain st ti why stale newCommit).s.tasks =
      putTask (boundTasks st.s.tasks ti) ti (reranTask ((boundTasks st.s.tasks ti).getD ti default) why stale) := by
  unfold rerunAgain
  rw [tellMerger_tasks, bindReruns_tasks, bindMergePull_tasks]

/-- S3: a reset's rerun writes at most the task at `ti`, keeping its key. -/
theorem rerunAgain_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    Frame ti st.s.tasks (rerunAgain st ti why stale newCommit).s.tasks := by
  unfold rerunAgain
  rw [tellMerger_tasks]
  exact (bindMergePull_frame st ti).trans (bindReruns_frame _ ti why stale newCommit)

/-- S3: what follows an entry writes at most the task it entered, at its id's index, keeping its key: the start of its
first stale step at the merge writes no task, and since a0b5c07f (commit 250e434d) a reset recorded before the merge
runs its stale steps again there (`rerunAgain`). -/
theorem afterEntry_frame (st : Stepping) (t : Task) (step : LineStep) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (afterEntry st t step).s.tasks := by
  unfold afterEntry
  split
  · exact Frame.refl _ _
  · dsimp only
    split
    · split
      · exact Frame.refl _ _
      · exact rerunAgain_frame _ _ _ _ _
    · rw [tellMerger_tasks, oweRerun_tasks]
      exact Frame.refl _ _

/-- A write of a task in its own state keeps every task's state. -/
theorem getD_putTask_state {l : List Task} {i j : Nat} {u : Task} (hu : u.state = (l.getD i default).state) :
    ((putTask l i u).getD j default).state = (l.getD j default).state := by
  unfold putTask
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < l.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hu
    · rw [List.set_eq_of_length_le (by omega)]
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]

/-- 08819779: the bind of a task's merge keeps every task's state. -/
theorem boundTasks_state (ts : List Task) (ti j : Nat) :
    ((boundTasks ts ti).getD j default).state = (ts.getD j default).state := by
  unfold boundTasks
  dsimp only
  split
  · rfl
  · exact getD_putTask_state rfl

/-- S3: a reset's rerun keeps every task's state: it writes the task's merge binding and reruns alone. -/
theorem rerunAgain_state (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) (j : Nat) :
    ((rerunAgain st ti why stale newCommit).s.tasks.getD j default).state = (st.s.tasks.getD j default).state := by
  rw [rerunAgain_tasks]
  exact (getD_putTask_state (reranTask_state _ why stale)).trans (boundTasks_state _ _ _)

/-- S3: what follows an entry keeps every task's state, a0b5c07f's reset (`rerunAgain`) included. -/
theorem afterEntry_state (st : Stepping) (t : Task) (step : LineStep) (j : Nat) :
    ((afterEntry st t step).s.tasks.getD j default).state = (st.s.tasks.getD j default).state := by
  unfold afterEntry
  split
  · rfl
  · dsimp only
    split
    · split
      · rfl
      · exact rerunAgain_state _ _ _ _ _ _
    · rw [tellMerger_tasks, oweRerun_tasks]

/-- S3: what follows an entry writes no task where it runs no reset recorded before the merge: off a merge, with stale
steps to run (the start of the first writes no task), or with no such reset (no reviewer's step, the pull request not
open, the approval yes, or no reason recorded). Restated since a0b5c07f (commit 250e434d) from every entry: that reset
(`rerunAgain`) writes the task's merge binding and reruns. -/
theorem afterEntry_tasks (st : Stepping) (t : Task) (step : LineStep)
    (h : step.phase ≠ Merging ∨ t.reruns.isEmpty = false ∨ (rolePlace t Reviewer == 0 ||
      st.s.pullRequest.state != PullRequestOpen || st.s.pullRequest.approval.yes ||
      st.s.pullRequest.resetWhy == "") = true) :
    (afterEntry st t step).s.tasks = st.s.tasks := by
  unfold afterEntry
  split
  · rfl
  · rename_i hm
    dsimp only
    split
    · rename_i he
      split
      · rfl
      · rename_i hr
        exfalso
        rcases h with h | h | h
        · exact hm (by simpa using h)
        · exact absurd (he.symm.trans h) (by decide)
        · exact hr h
    · rw [tellMerger_tasks, oweRerun_tasks]

/-- S3: a reset writes the task at `ti` alone, where the approval read yes and the task is at its merge
(`resetAtMerge`, since a0b5c07f also held there): its merge's binding and its reruns (`rerunAgain_tasks`); anywhere
else it writes no task. Restated from the reruns joined alone (`Faults/ResetBindsNoMerge.lean`). -/
theorem resetApproval_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (resetApproval st ti why stale newCommit).s.tasks = st.s.tasks ∨
      (resetApproval st ti why stale newCommit).s.tasks =
        putTask (boundTasks st.s.tasks ti) ti (reranTask ((boundTasks st.s.tasks ti).getD ti default) why stale) := by
  unfold resetApproval
  split
  · exact Or.inl rfl
  · dsimp only
    split
    · exact Or.inr (rerunAgain_tasks _ _ _ _ _)
    · exact Or.inl rfl

/-- S3 (Go 095e77b9, a0b5c07f): where the approval reads yes and the task at `ti` is at its merge (`resetAtMerge`:
standing there, or held there), a reset clears the approval (since c2101c3a `Approval{}`, its approved head with it) and
runs the stale steps again (`rerunAgain`). -/
theorem resetApproval_atMerge {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hyes : st.s.pullRequest.approval.yes = true) (hm : resetAtMerge (st.s.tasks.getD ti default) = true) :
    resetApproval st ti why stale newCommit =
      rerunAgain { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } ti
        why stale newCommit := by
  unfold resetApproval
  simp only [hyes, hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3 (Go 095e77b9): where the approval reads yes and the task at `ti` stands at its merge, a reset clears the approval
(since c2101c3a `Approval{}`, its approved head with it) and runs the stale steps again (`rerunAgain`). -/
theorem resetApproval_merging {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hyes : st.s.pullRequest.approval.yes = true) (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    resetApproval st ti why stale newCommit =
      rerunAgain { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } ti
        why stale newCommit :=
  resetApproval_atMerge hyes (by unfold resetAtMerge; rw [beq_iff_eq.mpr hstand, Bool.true_or])

/-- S3 (Go 095e77b9, a0b5c07f): where the task at `ti` is not at its merge (`resetAtMerge`: neither standing nor held
there), a reset writes the approval (since c2101c3a `Approval{}`) and why it reset alone: it joins no reruns and owes
nothing. Restated from a task that does not stand at its merge: since a0b5c07f (commit 250e434d) a task held there
counts as at it. -/
theorem resetApproval_off {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hm : resetAtMerge (st.s.tasks.getD ti default) = false) :
    resetApproval st ti why stale newCommit = st ∨
      resetApproval st ti why stale newCommit =
        { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } := by
  cases hy : st.s.pullRequest.approval.yes
  · left
    unfold resetApproval
    simp only [hy, Bool.not_false, ↓reduceIte]
  · right
    unfold resetApproval
    simp only [hy, hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3: what follows an entry at a step that is no merge changes nothing. -/
theorem afterEntry_of_ne (st : Stepping) (t : Task) (step : LineStep) (h : step.phase ≠ Merging) :
    afterEntry st t step = st := by
  have h' : (step.phase != Merging) = true := by simpa using h
  unfold afterEntry
  rw [if_pos h']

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

/-- The task a stale step's pass at the merge writes at `ti`: its reruns but the first, and, with none left, no reason
for them (`withoutReruns`, since 08819779; `Faults/RerunWhyKept.lean`). -/
def passedRerun (st : Stepping) (ti : Nat) : Task :=
  let t := { st.s.tasks.getD ti default with reruns := (st.s.tasks.getD ti default).reruns.drop 1 }
  if t.reruns.isEmpty then withoutReruns t else t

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
      else tellMerger (oweRerun (rerunEnded st ti w) ti) ti := by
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
  exact h.2.1.2

theorem rerunTakes_onMain {st : Stepping} {ti : Nat} {w : StepRecord} (h : rerunTakes st ti w = true) :
    onMainByOwnPullRequest (passedRerun st ti) = true := by
  unfold rerunTakes takesMergeNow takesMergeAtMove at h
  simp only [Bool.and_eq_true] at h
  exact h.2.1.1.1

/-- A stale step that passes is the first of the reruns of a task of the list. -/
theorem rerunPassed_lt {st : Stepping} {ti : Nat} {place : Int64}
    (h : ¬ ((st.s.tasks.getD ti default).reruns.head? != some place) = true) : ti < st.s.tasks.length := by
  refine Classical.byContradiction fun hge => h ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rfl

/-- What a stale step's pass writes of the tasks: nothing, its task's reruns, or, where it takes the merge already made
(`rerunTakes`), its task's reruns and then that task, verifying, at its id's index. -/
theorem rerunPassed_tasks (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    (rerunPassed st ti place w).s.tasks = st.s.tasks ∨
      (rerunPassed st ti place w).s.tasks = putTask st.s.tasks ti (passedRerun st ti) ∨
      (rerunTakes st ti w = true ∧ ti < st.s.tasks.length ∧
        (rerunPassed st ti place w).s.tasks = putTask (putTask st.s.tasks ti (passedRerun st ti))
          (taskIndex (putTask st.s.tasks ti (passedRerun st ti)) (passedRerun st ti).id).1
          { passedRerun st ti with state := TaskVerifying }) := by
  rw [rerunPassed_eq]
  split
  · exact Or.inl rfl
  · rename_i hh
    split
    · rename_i ht
      refine Or.inr (Or.inr ⟨ht, rerunPassed_lt hh, ?_⟩)
      rw [takeMerge_tasks, rerunEnded_tasks]
    · refine Or.inr (Or.inl ?_)
      rw [tellMerger_tasks, oweRerun_tasks, rerunEnded_tasks]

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

/-- What every start of a stale step at the merge keeps (`oweRerun`), and every reset of a replacement pull request at a
task's merge (`resetForReplacement`), the settle's pass of the carried reruns keeps. Restated from the start alone: since
a0b5c07f (commits 4187ac3c and 54283899) the pass resets a task whose merge a replacement took first
(`resetsForReplacement`), and since 08819779 the start takes no reason. -/
theorem oweCarriedReruns_induct {P : Stepping → Prop} (st : Stepping) (h : P st)
    (hstep : ∀ x ti, P x → P (oweRerun x ti)) (hreset : ∀ x ti, P x → P (resetForReplacement x ti)) :
    P (oweCarriedReruns st) := by
  unfold oweCarriedReruns
  generalize List.range st.s.tasks.length = l
  induction l generalizing st with
  | nil => exact h
  | cons ti l ih =>
    rw [List.foldl_cons]
    refine ih _ ?_
    unfold oweCarriedRerun
    dsimp only
    split
    · exact hreset _ _ h
    · split
      · exact h
      · split
        · exact h
        · exact hstep _ _ h

/-- A task off its merge is no replacement at its merge. -/
theorem replacedAtMerge_of_standing {t : Task} (h : standing t ≠ Merging) : replacedAtMerge t = false := by
  unfold replacedAtMerge
  simp only [beq_eq_false_iff_ne.mpr h, Bool.false_and]

/-- Where the task at `ti` is no replacement at its merge, `resetForReplacement` does not reset it. -/
theorem resetsForReplacement_of_not {st : Stepping} {ti : Nat}
    (h : replacedAtMerge (st.s.tasks.getD ti default) = false) : resetsForReplacement st ti = false := by
  unfold resetsForReplacement
  simp only [h, Bool.false_and]

/-- Where no task is a replacement at its merge, the start of the carried reruns writes no task. Restated from every
state: since a0b5c07f the pass's reset of a replacement (`resetForReplacement`) writes its task's binding and reruns. -/
theorem oweCarriedReruns_tasks (st : Stepping) (h : ∀ ti, replacedAtMerge (st.s.tasks.getD ti default) = false) :
    (oweCarriedReruns st).s.tasks = st.s.tasks :=
  oweCarriedReruns_induct (P := fun x => x.s.tasks = st.s.tasks) st rfl
    (fun x ti (hx : x.s.tasks = st.s.tasks) => (oweRerun_tasks x ti).trans hx)
    (fun x ti (hx : x.s.tasks = st.s.tasks) => by
      show (resetForReplacement x ti).s.tasks = st.s.tasks
      rw [resetForReplacement_of_not x ti (by rw [hx]; exact h ti)]
      exact hx)

/-- Where no task stands at its merge with reruns or as a replacement, the start of the carried reruns changes nothing.
Restated from a task with no reruns: since a0b5c07f a replacement at its merge is reset whatever its reruns. -/
theorem oweCarriedReruns_of_none (st : Stepping)
    (h : ∀ t ∈ st.s.tasks, (t.reruns = [] ∧ replacedAtMerge t = false) ∨ standing t ≠ Merging) :
    oweCarriedReruns st = st := by
  have hg : ∀ ti, ((st.s.tasks.getD ti default).reruns = [] ∧
      replacedAtMerge (st.s.tasks.getD ti default) = false) ∨ standing (st.s.tasks.getD ti default) ≠ Merging := by
    intro ti
    by_cases hti : ti < st.s.tasks.length
    · exact h _ (by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti]; exact List.getElem_mem hti)
    · left
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
      exact ⟨rfl, by decide +kernel⟩
  have hstep : ∀ ti, oweCarriedRerun st ti = st := by
    intro ti
    have hrep : replacedAtMerge (st.s.tasks.getD ti default) = false := by
      rcases hg ti with ⟨-, hr⟩ | hs
      · exact hr
      · exact replacedAtMerge_of_standing hs
    unfold oweCarriedRerun
    dsimp only
    simp only [resetsForReplacement_of_not hrep, Bool.false_eq_true, ↓reduceIte]
    rcases hg ti with ⟨hr, -⟩ | hs
    · rw [hr]
      all_goals rfl
    · split
      · rfl
      · exact if_pos (by simp [hs])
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

/-- `enter` writes at most the task at its id's index, keeping its key. Since 08819779 it first binds the task found at
that index to its own open pull request at its merge (`bindMergePull_frame`) and reads it again there; since a0b5c07f
what follows the entry may run a reset recorded before the merge (`afterEntry_frame`). -/
theorem enter_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, forgetRunningAgent_tasks]
  generalize hI : taskIndex st.s.tasks t.id = I at hk ⊢
  obtain ⟨bi, bound⟩ := I
  dsimp only at hk ⊢
  -- The stepping the hold reads (`S1`) and the task it holds (`t1`): the bound stepping and the task read again at
  -- `bi` where the task's id is found, else the input with its running agent forgotten and the task as given.
  cases bound
  case' false =>
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hi1 : (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1 = bi := by
      rw [forgetRunningAgent_tasks, hI]
    have hk1 : key t = key ((forgetRunningAgent st t.id).s.tasks.getD
        (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1 default) := by
      rw [hi1, forgetRunningAgent_tasks]
      exact hk
    have hF1 : Frame bi st.s.tasks (forgetRunningAgent st t.id).s.tasks := by
      rw [forgetRunningAgent_tasks]
      exact Frame.refl _ _
    generalize forgetRunningAgent st t.id = S1 at hi1 hk1 hF1 ⊢
    generalize t = t1 at hi1 hk1 ⊢
  case' true =>
    simp only [eq_self_iff_true, ↓reduceIte]
    have hF1 : Frame bi st.s.tasks (bindMergePull (forgetRunningAgent st t.id) bi).s.tasks := by
      have h0 := bindMergePull_frame (forgetRunningAgent st t.id) bi
      rw [forgetRunningAgent_tasks] at h0
      exact h0
    have hself0 := taskIndex_getD_self st.s.tasks t.id
    rw [hI] at hself0
    dsimp only at hself0
    have hid : ((bindMergePull (forgetRunningAgent st t.id) bi).s.tasks.getD bi default).id =
        (st.s.tasks.getD bi default).id := congrArg Prod.fst (hF1.key_eq bi)
    have hi1 : (taskIndex (bindMergePull (forgetRunningAgent st t.id) bi).s.tasks
        ((bindMergePull (forgetRunningAgent st t.id) bi).s.tasks.getD bi default).id).1 = bi := by
      rw [hF1.taskIndex, hid, hself0]
    have hk1 : key ((bindMergePull (forgetRunningAgent st t.id) bi).s.tasks.getD bi default) =
        key ((bindMergePull (forgetRunningAgent st t.id) bi).s.tasks.getD
          (taskIndex (bindMergePull (forgetRunningAgent st t.id) bi).s.tasks
            ((bindMergePull (forgetRunningAgent st t.id) bi).s.tasks.getD bi default).id).1 default) := by
      rw [hi1]
    generalize bindMergePull (forgetRunningAgent st t.id) bi = S1 at hF1 hi1 hk1 ⊢
    generalize S1.s.tasks.getD bi default = t1 at hi1 hk1 ⊢
  all_goals
    have h1 := holdsStart_frame S1 t1 mb c reason ended hk1
    rw [hi1] at h1
    generalize holdsStart S1 t1 mb c reason ended = p at h1 ⊢
    obtain ⟨holds, st2⟩ := p
    dsimp only at h1 ⊢
    have hi : taskIndex st2.s.tasks t1.id = taskIndex S1.s.tasks t1.id := h1.taskIndex t1.id
    have hself := taskIndex_getD_self st2.s.tasks t1.id
    rw [hi, hi1] at hself
    rw [hi, hi1]
    refine hF1.trans ?_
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
        · have hR := enterReady_frame st2 (st2.s.tasks.getD bi default)
            (stepAt (st2.s.tasks.getD bi default) (st2.s.tasks.getD bi default).«at»).1
            (claimOf st2.s (st2.s.tasks.getD bi default) (st2.s.tasks.getD bi default).«at»)
            mb c reason ended false default (by rw [hself])
          rw [hself] at hR
          have hA := afterEntry_frame
            (enterReady st2 (st2.s.tasks.getD bi default)
              (stepAt (st2.s.tasks.getD bi default) (st2.s.tasks.getD bi default).«at»).1
              (claimOf st2.s (st2.s.tasks.getD bi default) (st2.s.tasks.getD bi default).«at»)
              mb c reason ended false default)
            (st2.s.tasks.getD bi default) (stepAt (st2.s.tasks.getD bi default) (st2.s.tasks.getD bi default).«at»).1
          rw [hR.taskIndex, hself] at hA
          exact hR.trans hA

end Workflow.Rows
