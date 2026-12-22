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

/-- S3: telling the merger writes no task. -/
theorem tellMerger_tasks (st : Stepping) (ti : Nat) : (tellMerger st ti).s.tasks = st.s.tasks := by
  unfold tellMerger
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals rfl

/-- S3: the rerun of a stale step keeps every task as it stood. Since 08819779 it reads why from the task
(`Task.rerunWhy`), so it takes no reason. -/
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

/-- The tasks `bindMergePull` (Go `core/workflow/approval.go:286-294` at 08819779) leaves, read on the tasks alone: the
task at `ti`, standing at its merge and bound to no pull request, bound to its own open one (`boundToOwn`). -/
def boundTasks (l : List Task) (ti : Nat) : List Task :=
  let t := l.getD ti default
  if (t.mergePull != 0 || t.pullNumber == 0 || t.pullState != PullRequestOpen || standing t != Merging) = true then l
  else putTask l ti (boundToOwn t)

theorem bindMergePull_tasks (st : Stepping) (ti : Nat) : (bindMergePull st ti).s.tasks = boundTasks st.s.tasks ti := by
  unfold bindMergePull boundTasks
  dsimp only
  split <;> rfl

/-- The task at `ti` after the bind: as it was, or bound to its own pull request. -/
theorem boundTasks_getD (l : List Task) (ti : Nat) :
    (boundTasks l ti).getD ti default = l.getD ti default ∨
      (boundTasks l ti).getD ti default = boundToOwn (l.getD ti default) := by
  unfold boundTasks
  dsimp only
  split
  · exact Or.inl rfl
  · unfold putTask
    rcases Nat.lt_or_ge ti l.length with hi | hi
    · right
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
    · left
      rw [List.set_eq_of_length_le hi]

theorem boundTasks_frame (l : List Task) (ti : Nat) : Frame ti l (boundTasks l ti) := by
  unfold boundTasks
  dsimp only
  split
  · exact Frame.refl _ _
  · exact Frame.put rfl

/-- The task `bindReruns` writes (Go `core/workflow/approval.go:267-284` at 08819779): `t` with `stale` joined to its
reruns, owed for `why`, or none and no reason where the join is empty (`withoutReruns`). -/
def rerunsJoined (t : Task) (why : String) (stale : List Int64) : Task :=
  { t with reruns := joinReruns t stale, rerunWhy := if (joinReruns t stale).isEmpty then "" else why }

/-- `bindReruns`' own form of the task it writes is `rerunsJoined`. -/
theorem bindReruns_task (t : Task) (why : String) (stale : List Int64) :
    (if (joinReruns t stale).isEmpty = true then withoutReruns t
      else { withoutReruns t with reruns := joinReruns t stale, rerunWhy := why }) = rerunsJoined t why stale := by
  unfold rerunsJoined withoutReruns
  split
  · rename_i hj
    (rw [List.isEmpty_iff.mp hj]) <;> rfl
  · rfl

/-- The withdrawal of a reset's unrun rerun starts reads of the task only its id, its reruns, its place and its line. -/
theorem supersedeReruns_congr (st : Stepping) {t u : Task} (h1 : u.id = t.id) (h2 : u.reruns = t.reruns)
    (h3 : u.«at» = t.«at») (h4 : u.line = t.line) : supersedeReruns st u = supersedeReruns st t := by
  have hs : ∀ p, stepAt u p = stepAt t p := fun p => by unfold stepAt; rw [h4]
  unfold supersedeReruns
  simp only [h1, h2, h3, hs]

/-- 08819779: the join of the stale steps writes the task at `ti` alone (`rerunsJoined`). -/
theorem bindReruns_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (bindReruns st ti why stale newCommit).s.tasks =
      putTask st.s.tasks ti (rerunsJoined (st.s.tasks.getD ti default) why stale) := by
  unfold bindReruns
  dsimp only
  rw [ite_s_tasks, oweRerun_tasks, ite_self]
  show putTask (supersedeReruns st _).s.tasks ti _ = _
  rw [supersedeReruns_tasks]
  all_goals
    congr 1
    exact bindReruns_task _ _ _

/-- S3: a reset's rerun writes the task at `ti` alone: since 08819779 its merge bound to its own pull request where it
was bound to none (`bindMergePull`), then its reruns joined with the stale steps, owed for `why` (`bindReruns`). Old
form, before 08819779: `= putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := joinReruns
(st.s.tasks.getD ti default) stale }`; 08819779 makes it false, since the reset writes the task's merge binding and its
reruns' reason too (`Faults/ResetBindsNoMerge.lean`, `old_rerunAgain_tasks_false`). -/
theorem rerunAgain_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (rerunAgain st ti why stale newCommit).s.tasks =
      putTask (boundTasks st.s.tasks ti) ti (rerunsJoined ((boundTasks st.s.tasks ti).getD ti default) why stale) := by
  unfold rerunAgain
  rw [tellMerger_tasks, bindReruns_tasks, bindMergePull_tasks]

/-- A reset's rerun keeps every task but the one at `ti`, and that one's id, place, count of returns and line. -/
theorem rerunAgain_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    Frame ti st.s.tasks (rerunAgain st ti why stale newCommit).s.tasks := by
  rw [rerunAgain_tasks]
  exact (boundTasks_frame st.s.tasks ti).trans (Frame.put rfl)

/-- What follows an entry writes at most the task it entered, keeping its key: since a0b5c07f (Go commit 250e434d) an
entry of a merge whose approval reset before any was given resets it (`rerunAgain`). Old form `afterEntry_tasks`:
`(afterEntry st t step).s.tasks = st.s.tasks`, false since a0b5c07f for that reset. -/
theorem afterEntry_frame (st : Stepping) (t : Task) (step : LineStep) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (afterEntry st t step).s.tasks := by
  unfold afterEntry
  dsimp only
  split
  · exact Frame.refl _ _
  · split
    · split
      · exact Frame.refl _ _
      · exact rerunAgain_frame _ _ _ _ _
    · rw [tellMerger_tasks, oweRerun_tasks]
      exact Frame.refl _ _

/-- What follows an entry, by name: no task written, or the reset of the entered task's index (`rerunAgain`, a0b5c07f),
which writes that task's merge binding, reruns and their reason alone (`rerunAgain_tasks`: its needs, line, wait and
state stay). -/
theorem afterEntry_tasks_cases (st : Stepping) (t : Task) (step : LineStep) :
    (afterEntry st t step).s.tasks = st.s.tasks ∨
      (afterEntry st t step).s.tasks = (rerunAgain st (taskIndex st.s.tasks t.id).1 st.s.pullRequest.resetWhy
        (stalePlaces st.s t true) true).s.tasks := by
  unfold afterEntry
  dsimp only
  split
  · exact Or.inl rfl
  · split
    · split
      · exact Or.inl rfl
      · exact Or.inr rfl
    · left
      rw [tellMerger_tasks, oweRerun_tasks]

/-- S3: a reset writes the task at `ti` alone, where the approval read yes and the task stood at its merge (Go
095e77b9); anywhere else it writes no task. Old form, before 08819779: the second disjunct `= putTask st.s.tasks ti {
st.s.tasks.getD ti default with reruns := joinReruns (st.s.tasks.getD ti default) stale }`; false since 08819779 for
the reason `rerunAgain_tasks` gives (`Faults/ResetBindsNoMerge.lean`). -/
theorem resetApproval_tasks (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (resetApproval st ti why stale newCommit).s.tasks = st.s.tasks ∨
      (resetApproval st ti why stale newCommit).s.tasks =
        putTask (boundTasks st.s.tasks ti) ti (rerunsJoined ((boundTasks st.s.tasks ti).getD ti default) why stale) := by
  unfold resetApproval
  split
  · exact Or.inl rfl
  · dsimp only
    split
    · exact Or.inr (rerunAgain_tasks _ _ _ _ _)
    · exact Or.inl rfl

/-- S3 (Go 095e77b9): where the approval reads yes and the task at `ti` is at its merge (`resetAtMerge`, since
a0b5c07f also held there), a reset clears the approval (since c2101c3a `Approval{}`, its approved head with it) and runs
the stale steps again (`rerunAgain`). -/
theorem resetApproval_merging {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hyes : st.s.pullRequest.approval.yes = true) (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    resetApproval st ti why stale newCommit =
      rerunAgain { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } ti
        why stale newCommit := by
  have hc : resetAtMerge (st.s.tasks.getD ti default) = true := by
    simp only [resetAtMerge, beq_iff_eq.mpr hstand, Bool.true_or]
  unfold resetApproval
  simp only [hyes, hc, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3 (Go 095e77b9): where the task at `ti` is not at its merge, a reset writes the approval (since c2101c3a
`Approval{}`) and why it reset alone: it joins no reruns and owes nothing. Old form: the premise `standing
(st.s.tasks.getD ti default) ≠ Merging`; since a0b5c07f (Go commit 250e434d) a task held at its merge also counts as at
it (`resetAtMerge`), so a held task at its merge step reruns there. -/
theorem resetApproval_off {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hstand : resetAtMerge (st.s.tasks.getD ti default) = false) :
    resetApproval st ti why stale newCommit = st ∨
      resetApproval st ti why stale newCommit =
        { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } := by
  cases hy : st.s.pullRequest.approval.yes
  · left
    unfold resetApproval
    simp only [hy, Bool.not_false, ↓reduceIte]
  · right
    unfold resetApproval
    simp only [hy, hstand, Bool.not_true, Bool.false_eq_true, ↓reduceIte]

/-- S3: what follows an entry at a step that is no merge changes nothing. -/
theorem afterEntry_of_ne (st : Stepping) (t : Task) (step : LineStep) (h : step.phase ≠ Merging) :
    afterEntry st t step = st := by
  have h' : (step.phase != Merging) = true := by simpa using h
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

/-- The task a stale step's pass at the merge writes at `ti`: its reruns but the first, and, where none is left, no
reason for them (since 08819779, `withoutReruns`; `Faults/RerunWhyKept.lean`). Old form: `{ st.s.tasks.getD ti default
with reruns := (st.s.tasks.getD ti default).reruns.drop 1 }`, false at the last rerun's pass
(`Faults/RerunWhyKept.lean`, `old_rerunPassed_tasks_false`). -/
def passedRerun (st : Stepping) (ti : Nat) : Task :=
  { st.s.tasks.getD ti default with
    reruns := (st.s.tasks.getD ti default).reruns.drop 1
    rerunWhy := if ((st.s.tasks.getD ti default).reruns.drop 1).isEmpty then ""
      else (st.s.tasks.getD ti default).rerunWhy }

/-- `rerunPassed`'s own form of the task it writes is `passedRerun`. -/
theorem passedRerun_task (st : Stepping) (ti : Nat) :
    (if ((st.s.tasks.getD ti default).reruns.drop 1).isEmpty = true then
        withoutReruns { st.s.tasks.getD ti default with reruns := (st.s.tasks.getD ti default).reruns.drop 1 }
      else { st.s.tasks.getD ti default with reruns := (st.s.tasks.getD ti default).reruns.drop 1 }) =
      passedRerun st ti := by
  unfold passedRerun withoutReruns
  split
  · rename_i hj
    (rw [List.isEmpty_iff.mp hj]) <;> rfl
  · rfl

/-- The stepping a stale step's pass leaves before its last line: the task written (`passedRerun`), its running agent
forgotten, its run ended passed. -/
def rerunEnded (st : Stepping) (ti : Nat) (w : StepRecord) : Stepping :=
  (emit (forgetRunningAgent { st with s.tasks := putTask st.s.tasks ti (passedRerun st ti) } (passedRerun st ti).id)
    { (default : Effect) with kind := EffectEndStep, step := { w with result := ResultPassed } }).2

/-- The pass takes the merge already made (bc1627a4): the task's place is a step of its line and `takesMergeNow` (its own
pull request merged to main, no close held, no rerun left, since 08819779 no replacement at the merge). -/
def rerunTakes (st : Stepping) (ti : Nat) (w : StepRecord) : Bool :=
  (stepAt (passedRerun st ti) (passedRerun st ti).«at»).2 && takesMergeNow (rerunEnded st ti w).s (passedRerun st ti)

theorem rerunPassed_eq (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord) :
    rerunPassed st ti place w =
      if ((st.s.tasks.getD ti default).reruns.head? != some place) = true then st
      else if rerunTakes st ti w = true then
        takeMerge (rerunEnded st ti w) (passedRerun st ti) (stepAt (passedRerun st ti) (passedRerun st ti).«at»).1
          (claimOf (rerunEnded st ti w).s (passedRerun st ti) (passedRerun st ti).«at») default
      else tellMerger (oweRerun (rerunEnded st ti w) ti) ti := by
  unfold rerunPassed rerunTakes rerunEnded
  dsimp only
  (rw [passedRerun_task]) <;> rfl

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

/-- What every start of a stale step at the merge keeps (`oweRerun`), and, since 08819779, every reset of a replacement
at the merge (`resetForReplacement`), the settle's pass of the carried reruns keeps. Old form: the one step premise
`∀ x ti why, P x → P (oweRerun x ti why)`; 08819779's `oweCarriedRerun` resets a replacement first
(`Faults/SettleKeepsReplaced.lean`). -/
theorem oweCarriedReruns_induct {P : Stepping → Prop} (st : Stepping) (h : P st)
    (hstep : ∀ x ti, P x → P (oweRerun x ti)) (hreset : ∀ x ti, P x → P (resetForReplacement x ti)) :
    P (oweCarriedReruns st) := by
  unfold oweCarriedReruns
  generalize List.range st.s.tasks.length = l
  induction l generalizing st with
  | nil => exact h
  | cons ti l ih =>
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

/-- 08819779: the reset of a replacement at the merge writes the task at `ti` alone, keeping its key. -/
theorem resetForReplacement_frame (st : Stepping) (ti : Nat) :
    Frame ti st.s.tasks (resetForReplacement st ti).s.tasks := by
  unfold resetForReplacement
  dsimp only
  split
  · exact Frame.refl _ _
  · rw [tellMerger_tasks, bindReruns_tasks]
    refine Frame.trans (b := putTask st.s.tasks ti (boundToOwn (st.s.tasks.getD ti default))) (Frame.put rfl) ?_
    repeat' split
    all_goals exact Frame.put rfl

/-- The settle's pass of the carried reruns keeps every task's id. Old form: `(oweCarriedReruns st).s.tasks =
st.s.tasks`; false since 08819779, whose pass resets a replacement at the merge, a write of its task
(`Faults/SettleKeepsReplaced.lean`). -/
theorem oweCarriedReruns_ids (st : Stepping) :
    (oweCarriedReruns st).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  oweCarriedReruns_induct (P := fun x => x.s.tasks.map (·.id) = st.s.tasks.map (·.id)) st rfl
    (fun x ti hx => by rw [oweRerun_tasks]; exact hx)
    (fun x ti hx => (resetForReplacement_frame x ti).ids.trans hx)

/-- Where no task stands at its merge with reruns or a replacement, the start of the carried reruns changes nothing.
Old form: the premise `∀ t ∈ st.s.tasks, t.reruns = [] ∨ standing t ≠ Merging`; since 08819779 the pass also resets a
task with no reruns whose merge a replacement took (`resetForReplacement`, `Faults/SettleKeepsReplaced.lean`), so the
premise also reads that no such task stands at its merge. -/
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
      exact ⟨rfl, rfl⟩
  have hstep : ∀ ti, oweCarriedRerun st ti = st := by
    intro ti
    have hrep : replacedAtMerge (st.s.tasks.getD ti default) = false := by
      rcases hg ti with ⟨-, hrep⟩ | hs
      · exact hrep
      · -- `simp` would rewrite `getD` to `[ti]?.getD` before it reads `hs`; rewrite with the `==` fact instead.
        have hb : (standing (st.s.tasks.getD ti default) == Merging) = false := beq_eq_false_iff_ne.mpr hs
        unfold replacedAtMerge
        (rw [hb]) <;> rfl
    have hrs : resetsForReplacement st ti = false := by
      unfold resetsForReplacement
      dsimp only
      (rw [hrep]) <;> rfl
    unfold oweCarriedRerun
    dsimp only
    rw [if_neg (by rw [hrs]; decide)]
    rcases hg ti with ⟨hr, -⟩ | hs
    · rw [hr]
      rfl
    · have hb : (standing (st.s.tasks.getD ti default) != Merging) = true := bne_iff_ne.mpr hs
      split
      · rfl
      · rw [if_pos (by rw [hb, Bool.or_true, Bool.true_or])]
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

/-- `afterEntry_frame` at an index named apart. -/
theorem afterEntry_frame_at {X : Stepping} {t : Task} {step : LineStep} {k : Nat}
    (hk : (taskIndex X.s.tasks t.id).1 = k) : Frame k X.s.tasks (afterEntry X t step).s.tasks := by
  rw [← hk]
  exact afterEntry_frame X t step

/-- `enter` writes at most the task at its id's index, keeping its key. Since 08819779 it first binds that task's
merge to its own pull request (`bindMergePull`, a write of its merge binding alone) and reads the task again. -/
theorem enter_frame (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    Frame (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  rw [forgetRunningAgent_tasks]
  have hBf : Frame (taskIndex st.s.tasks t.id).1 st.s.tasks
      (if (taskIndex st.s.tasks t.id).snd = true then
        bindMergePull (forgetRunningAgent st t.id) (taskIndex st.s.tasks t.id).fst
      else forgetRunningAgent st t.id).s.tasks := by
    split
    · rw [bindMergePull_tasks, forgetRunningAgent_tasks]
      exact boundTasks_frame _ _
    · rw [forgetRunningAgent_tasks]
      exact Frame.refl _ _
  generalize (if (taskIndex st.s.tasks t.id).snd = true then
      bindMergePull (forgetRunningAgent st t.id) (taskIndex st.s.tasks t.id).fst
    else forgetRunningAgent st t.id) = B at hBf ⊢
  have hid0 : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id := (congrArg (·.1) hk).symm
  have hT : key (if (taskIndex st.s.tasks t.id).snd = true then
      B.s.tasks.getD (taskIndex st.s.tasks t.id).fst default else t) =
      key (B.s.tasks.getD (taskIndex st.s.tasks t.id).1 default) := by
    split
    · rfl
    · exact hk.trans (hBf.key_eq _).symm
  generalize (if (taskIndex st.s.tasks t.id).snd = true then
      B.s.tasks.getD (taskIndex st.s.tasks t.id).fst default else t) = T at hT ⊢
  have hTid : T.id = t.id := (congrArg (·.1) (hT.trans (hBf.key_eq _))).trans hid0
  have hkB : taskIndex B.s.tasks T.id = taskIndex st.s.tasks t.id := by
    rw [hBf.taskIndex, hTid]
  have h1 := holdsStart_frame B T mb c reason ended (by rw [hkB]; exact hT)
  rw [hkB] at h1
  refine hBf.trans ?_
  generalize holdsStart B T mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hi : taskIndex st2.s.tasks T.id = taskIndex st.s.tasks t.id := (h1.taskIndex T.id).trans hkB
  have hself := taskIndex_getD_self st2.s.tasks T.id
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
      · have := enterReady_frame st2 (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
          (stepAt (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»).1
          (claimOf st2.s (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»)
          mb c reason ended false default (by rw [hself])
        rw [hself] at this
        -- Since a0b5c07f what follows the entry may reset the entered task (`afterEntry_frame`).
        exact this.trans (afterEntry_frame_at (by rw [this.taskIndex]; exact hself))

end Workflow.Rows
