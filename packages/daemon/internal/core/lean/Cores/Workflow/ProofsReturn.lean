import Cores.Workflow.ProofsAttest
import Cores.Workflow.Rows.Frame

/-!
# What a return of failed inputs does to the tasks: `returnAttested`'s `returnInputs`

`Proofs.lean` needs, of a failed report on an attesting plan, what `returnAttested` writes besides its
tells (`returnAttested_tells`, in `ProofsAttest.lean`): the reporting task waits for attestation at
the place it stood, every failed input that is revocable goes back to its last implementing step, and no
other task changes.

Of the effects, `returnInputStep_effects` accounts for each returned input: `enter`'s effects for it,
with the failure details written by `oweFailedFrom` from where `enter`'s effects start.
`LastReturnedOwe` says what that search must do: the input's last `owe_task` or `await_agent` there at the place it
returns to, and no other effect, carries them (Go's 977ea3c3: where that place is a member of a group of joined steps,
the entry starts each member, and the failure goes on the start at that place).

The loop finds each input with `taskIndex`, which answers index 0 on a miss, and `enter` writes at
`taskIndex` of the task it enters. So the proof first shows that every id `failedInputs` names under
`!implements t` is a task id of the state (`failedInputs_found`), and that the loop keeps the list of
ids, so each write lands on the task of that id.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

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

theorem firstIndex_spec (id : String) : ∀ (ids : List String), id ∈ ids →
    ∃ k, firstIndex id ids = some k ∧ ids[k]? = some id
  | [], h => absurd h (by simp)
  | x :: xs, h => by
    by_cases hx : (x == id) = true
    · exact ⟨0, by simp [firstIndex, hx], by simpa using (beq_iff_eq.mp hx)⟩
    · have hm : id ∈ xs := by
        rcases List.mem_cons.mp h with h | h
        · exact absurd (beq_iff_eq.mpr h.symm) hx
        · exact h
      obtain ⟨k, hk, hg⟩ := firstIndex_spec id xs hm
      exact ⟨k + 1, by simp [firstIndex, hx, hk], by simpa using hg⟩

theorem taskIndex_found {tasks : List Task} {id : String} (h : id ∈ tasks.map (·.id)) :
    (taskIndex tasks id).2 = true ∧ (taskIndex tasks id).1 < tasks.length ∧
      (tasks.getD (taskIndex tasks id).1 default).id = id := by
  obtain ⟨k, hk, hg⟩ := firstIndex_spec id _ h
  rw [taskIndex_eq, hk]
  show true = true ∧ k < tasks.length ∧ (tasks.getD k default).id = id
  simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
  obtain ⟨u, hu, rfl⟩ := hg
  have hlt : k < tasks.length := (List.getElem?_eq_some_iff.mp hu).1
  refine ⟨rfl, hlt, ?_⟩
  simp [List.getD_eq_getElem?_getD, hu]

theorem firstIndex_set_existing (id : String) : ∀ (ids : List String) (k : Nat),
    firstIndex id ids = some k → ids.set k id = ids
  | [], _, h => by simp [firstIndex] at h
  | x :: xs, k, h => by
    by_cases hx : (x == id) = true
    · simp only [firstIndex, hx, ↓reduceIte, Option.some.injEq] at h
      subst k
      simp [beq_iff_eq.mp hx]
    · cases hi : firstIndex id xs with
      | none => simp [firstIndex, hx, hi] at h
      | some n =>
        have hk : n + 1 = k := by simpa [firstIndex, hx, hi] using h
        subst k
        simp [firstIndex_set_existing id xs n hi]

theorem taskIndex_replace_first (tasks : List Task) (id : String) (t : Task) (ht : t.id = id) :
    (taskIndex (putTask tasks (taskIndex tasks id).1 t) id).1 = (taskIndex tasks id).1 := by
  cases hi : firstIndex id (tasks.map (·.id)) with
  | some k =>
    have hids : (putTask tasks (taskIndex tasks id).1 t).map (·.id) = tasks.map (·.id) := by
      simp only [putTask, List.map_set, ht, taskIndex_eq, hi, Option.map_some, Option.getD_some]
      exact firstIndex_set_existing id _ k hi
    rw [taskIndex_of_ids id hids]
  | none =>
    have hk : (taskIndex tasks id).1 = 0 := by simp [taskIndex_eq, hi]
    rw [hk]
    cases tasks with
    | nil => simp [putTask, taskIndex_eq, firstIndex]
    | cons a as => simp [putTask, taskIndex_eq, firstIndex, ht]

theorem taskIndex_replace_absent_coverage :
    let tasks := [{ (default : Task) with id := "other" }]
    let replacement := { (default : Task) with id := "new" }
    (taskIndex tasks "new") = (0, false) ∧
      (taskIndex (putTask tasks (taskIndex tasks "new").1 replacement) "new") = (0, true) := by
  decide

theorem getD_id_of_ids : ∀ {a b : List Task}, a.map (·.id) = b.map (·.id) → ∀ j,
    (a.getD j default).id = (b.getD j default).id
  | [], [], _, _ => rfl
  | [], _ :: _, h, _ => absurd h (by simp)
  | _ :: _, [], h, _ => absurd h (by simp)
  | x :: xs, y :: ys, h, j => by
    simp only [List.map_cons, List.cons.injEq] at h
    cases j with
    | zero => simpa using h.1
    | succ j => simpa using getD_id_of_ids h.2 j

theorem ids_set {a : List Task} {k : Nat} {u : Task} (h : u.id = (a.getD k default).id) :
    (a.set k u).map (·.id) = a.map (·.id) := by
  rw [List.map_set]
  by_cases hk : k < a.length
  · apply List.ext_getElem (by simp)
    intro n h1 h2
    simp only [List.getElem_set, List.getElem_map]
    split
    · subst_vars
      simp [h, List.getD_eq_getElem?_getD, hk]
    · rfl
  · simp only [List.length_map, Nat.not_lt] at hk ⊢
    exact List.set_eq_of_length_le (by simpa using hk)

theorem getD_set_ne {α : Type} [Inhabited α] {a : List α} {i j : Nat} {u : α} (h : i ≠ j) :
    (a.set i u).getD j default = a.getD j default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne h]

theorem getD_set_self {α : Type} [Inhabited α] {a : List α} {i : Nat} {u : α} (h : i < a.length) :
    (a.set i u).getD i default = u := by
  simp [List.getD_eq_getElem?_getD, h]

/-! ## Every failed input is a task of the state -/

theorem implementationInputs_mem (tasks : List Task) (t : Task) :
    ∀ x ∈ implementationInputs tasks t, x ∈ tasks.map (·.id) := by
  unfold implementationInputs
  simp only [Id.run_bind]
  refine forIn_invariant_mem _ _ _ (fun (acc : List String) => ∀ x ∈ acc, x ∈ tasks.map (·.id)) ?_ ?_
  · simp
  intro u hu acc hacc
  split
  · intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · exact hacc x hx
    · simp only [List.mem_singleton] at hx
      subst hx
      exact List.mem_map_of_mem hu
  · exact hacc

theorem failedInputs_mem (s : State) (t : Task) (place entry : Int64) :
    ∀ x ∈ failedInputs s t place entry, x ∈ attestedInputs s t place := by
  unfold failedInputs
  simp only [Id.run_bind]
  refine forIn_invariant_mem _ _ _ (fun (acc : List String) => ∀ x ∈ acc, x ∈ attestedInputs s t place) ?_ ?_
  · simp
  intro id hid acc hacc
  split
  · intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · exact hacc x hx
    · simp only [List.mem_singleton] at hx
      subst hx
      exact hid
  · exact hacc

theorem failedInputs_found {s : State} {t : Task} {place entry : Int64} (himp : implements t = false) :
    ∀ x ∈ failedInputs s t place entry, x ∈ s.tasks.map (·.id) := by
  intro x hx
  have ha := failedInputs_mem s t place entry x hx
  unfold attestedInputs at ha
  simp only [himp, Bool.false_eq_true, ↓reduceIte] at ha
  repeat' split at ha
  all_goals first
    | exact absurd ha (by simp)
    | exact implementationInputs_mem s.tasks t x ha

/-! ## What `enter` writes -/

theorem lastImplementation_line {a b : Task} (h : a.line = b.line) :
    lastImplementation a = lastImplementation b := by
  unfold lastImplementation
  rw [h]

/-- `p` is `st` with at most the task at `k` replaced by one of `t`'s id, place and line, the same
applied keys and `movedAt`, and effects appended. -/
def WriteShape (st p : Stepping) (k : Nat) (t : Task) : Prop :=
  p.s.applied = st.s.applied ∧ p.s.movedAt = st.s.movedAt ∧
    (p.s.tasks = st.s.tasks ∨
      ∃ u, p.s.tasks = st.s.tasks.set k u ∧ u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) ∧
    ∃ m, p.effects = st.effects ++ m

theorem WriteShape.refl (st : Stepping) (k : Nat) (t : Task) : WriteShape st st k t :=
  ⟨rfl, rfl, Or.inl rfl, [], (List.append_nil _).symm⟩

theorem WriteShape.put {st : Stepping} {k : Nat} {t u : Task} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (a : Core.Time)
    (ht : s'.tasks = putTask st.s.tasks k u) (ha : s'.applied = st.s.applied) (hm : s'.movedAt = st.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := st.effects, «at» := a, group := g, carry := cy } k t :=
  ⟨ha, hm, Or.inr ⟨u, ht, hid, hat, hl⟩, [], (List.append_nil _).symm⟩

theorem WriteShape.upd {st q : Stepping} {k : Nat} {t : Task} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects, «at» := a, group := g, carry := cy } k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  exact ⟨ha.trans h1, hm.trans h2, ht ▸ h3, m, h4⟩

theorem WriteShape.replace {st q : Stepping} {k : Nat} {t u : Task} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = putTask q.s.tasks k u)
    (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := q.effects, «at» := a, group := g, carry := cy } k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  refine ⟨ha.trans h1, hm.trans h2, Or.inr ⟨u, ?_, hid, hat, hl⟩, m, h4⟩
  rw [ht]
  rcases h3 with h3 | ⟨v, h3, _, _, _⟩
  · rw [h3]
    rfl
  · rw [h3]
    simp [putTask, List.set_set]

theorem WriteShape.emit {st q : Stepping} {k : Nat} {t : Task} (e : Effect) (h : WriteShape st q k t) :
    WriteShape st (Workflow.emit q e).2 k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  exact ⟨h1, h2, h3, m ++ [{ e with id := q.s.lastEffect + 1 }], by simp [Workflow.emit, h4]⟩

theorem WriteShape.tellEnded {st q : Stepping} {k : Nat} {t : Task} (e : Notice) (h : WriteShape st q k t) :
    WriteShape st (Workflow.tellEnded q e) k t := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _
  · exact h

theorem WriteShape.owe {st q : Stepping} {k : Nat} {t : Task} (kind : EffectKind) (o : Owe)
    (h : WriteShape st q k t) : WriteShape st (Workflow.owe q kind o) k t := by
  unfold Workflow.owe
  exact WriteShape.upd _ ((h.emit _).emit _) rfl rfl rfl

theorem WriteShape.mootOwed {st q : Stepping} {k : Nat} {t : Task} (m : Owed → Bool) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootOwed q m by_) k t := by
  rw [mootOwed_eq]
  obtain ⟨h1, h2, h3, n, h4⟩ := h
  exact ⟨h1, h2, h3, n ++ emitted (mootOf q.s.issue by_) q.s.lastEffect (q.s.owed.filter m), by simp [h4]⟩

theorem WriteShape.updOn {st q : Stepping} {k : Nat} {t : Task} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (a : Core.Time)
    (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (h : WriteShape st q k t) :
    WriteShape st { s := s', effects := q.effects, «at» := a, group := g, carry := cy } k t :=
  WriteShape.upd a h ht ha hm

theorem WriteShape.append {st q : Stepping} {k : Nat} {t : Task} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (a : Core.Time) (m : List Effect)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects ++ m, «at» := a, group := g, carry := cy } k t := by
  obtain ⟨h1, h2, h3, m0, h4⟩ := h
  exact ⟨ha.trans h1, hm.trans h2, ht ▸ h3, m0 ++ m, by rw [h4, List.append_assoc]⟩

theorem WriteShape.forgetRunningAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.forgetRunningAgent q task) k t := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq q task
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.rememberRunningAgent {st q : Stepping} {k : Nat} {t : Task} (u : Task) (step : LineStep)
    (claim : String) (h : WriteShape st q k t) : WriteShape st (Workflow.rememberRunningAgent q u step claim) k t := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq q u step claim
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.rememberHeldRetroAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.rememberHeldRetroAgent q task) k t := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq q task
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.mootAgentTask {st q : Stepping} {k : Nat} {t : Task} (task : String) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootAgentTask q task by_) k t := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq q task by_
  rw [hr]
  exact WriteShape.append _ m h rfl rfl rfl

theorem WriteShape.mootAgentMember {st q : Stepping} {k : Nat} {t : Task} (task : String) (place : Int64)
    (by_ : Core.Withdrawal) (h : WriteShape st q k t) :
    WriteShape st (Workflow.mootAgentMember q task place by_) k t := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentMember_eq q task place by_
  rw [hr]
  exact WriteShape.append _ m h rfl rfl rfl

/-- A member's wait writes no task: what `q` kept, it keeps. -/
theorem WriteShape.waitMember {st q : Stepping} {k : Nat} {t : Task} (u : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) (h : WriteShape st q k t) :
    WriteShape st (Workflow.waitMember q u place step start since) k t := by
  have hm := WriteShape.mootAgentMember u.id place Core.EntrySuperseded h
  unfold Workflow.waitMember
  simp only [Id.run_bind, Id.run_pure]
  apply WriteShape.emit
  exact WriteShape.upd _ (hm.emit _) rfl rfl rfl

open Lean Elab Tactic in
/-- Fails unless the goal is `WriteShape` of a `Stepping.mk` literal. `WriteShape.updOn` unifies with
any state through structure eta, and would rewrite a state that is not a literal into itself
forever. -/
elab "guard_literal_state" : tactic => do
  let goal := (← instantiateMVars (← getMainTarget)).consumeMData
  unless goal.isAppOfArity ``Workflow.WriteShape 4 &&
      (goal.getArg! 1).isAppOfArity ``Workflow.Stepping.mk 5 do
    throwError "guard_literal_state: the state is not a `Stepping.mk` literal"

/-- Closes `WriteShape st p k t` where `p` is `base`'s state, or a record update or a task write of a
state it reaches, after emits, notices, owes and moots. Each rule matches its function by name: a
rule that unfolded the step's definitions to match would compare the state's sorted lists by
evaluation. A record update that keeps the tasks is tried before a task write, whose `rfl` would
unfold the updated state at default transparency. -/
macro "write_shape" base:term : tactic => `(tactic| repeat (first
  | with_reducible exact $base
  | with_reducible apply WriteShape.emit
  | with_reducible apply WriteShape.tellEnded
  | with_reducible apply WriteShape.owe
  | with_reducible apply WriteShape.mootOwed
  | with_reducible apply WriteShape.forgetRunningAgent
  | with_reducible apply WriteShape.rememberRunningAgent
  | with_reducible apply WriteShape.rememberHeldRetroAgent
  | with_reducible apply WriteShape.mootAgentTask
  | with_reducible apply WriteShape.mootAgentMember
  | with_reducible apply WriteShape.waitMember
  | ((with_reducible apply WriteShape.put) <;> rfl)
  | (guard_literal_state; with_reducible refine WriteShape.updOn _ rfl rfl rfl ?_)
  | (refine WriteShape.replace _ ?_ rfl rfl rfl rfl rfl rfl)
  | (refine WriteShape.upd _ $base ?_ ?_ ?_ <;> rfl)))

theorem holdRetro_shape (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    WriteShape st (holdRetro st ti t hold ended) ti t := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals write_shape WriteShape.refl st ti t

theorem awaitChildren_shape (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (r : String)
    (ended : Notice) : WriteShape st (awaitChildren st ti t mb c r ended) ti t := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals write_shape WriteShape.refl st ti t

theorem holdsStart_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (ended : Notice) :
    WriteShape st (holdsStart st t mb c r ended).2 (taskIndex st.s.tasks t.id).1 t := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals first
    | exact holdRetro_shape _ _ _ _ _
    | exact awaitChildren_shape _ _ _ _ _ _ _
    | write_shape WriteShape.refl st (taskIndex st.s.tasks t.id).1 t

/-- What `enter st t` writes: at most the task at `taskIndex` of `t`'s id, which keeps `t`'s id,
place and line. -/
def EnterShape (st p : Stepping) (t : Task) : Prop :=
  WriteShape st p (taskIndex st.s.tasks t.id).1 t

theorem EnterShape.index {st p : Stepping} {t : Task} (h : EnterShape st p t) :
    (taskIndex p.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 := by
  obtain ⟨_, _, ht, _⟩ := h
  rcases ht with ht | ⟨u, ht, hu, _, _⟩
  · rw [ht]
  · rw [ht]
    exact taskIndex_replace_first st.s.tasks t.id u hu

/-- Stated at `WriteShape`, not `EnterShape`, so `with_reducible apply` can try it on every branch of
`enter`: at `EnterShape` the match would unfold `takeMerge` against each branch that is not it. -/
theorem WriteShape.takeMerge {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (claim : String) (ended : Notice) :
    WriteShape st (Workflow.takeMerge q t step claim ended) (taskIndex st.s.tasks t.id).1 t := by
  have hi := EnterShape.index (t := t) h
  unfold Workflow.takeMerge
  simp only [Id.run_bind, Id.run_pure]
  rw [hi]
  write_shape h


theorem mootAgentTask_s_tasks (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.tasks = q.s.tasks := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq q task by_
  rw [h]

theorem WriteShape.waitAgent {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (start : Owe) (since : Core.Time) :
    WriteShape st (Workflow.waitAgent q t step start since) (taskIndex st.s.tasks t.id).1 t := by
  have hi := EnterShape.index (t := t) h
  have hm := WriteShape.mootAgentTask t.id Core.EntrySuperseded h
  have hi' : (taskIndex (Workflow.mootAgentTask q t.id Core.EntrySuperseded).s.tasks t.id).1 =
      (taskIndex st.s.tasks t.id).1 := by
    rw [mootAgentTask_s_tasks, hi]
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure]
  apply WriteShape.emit
  refine WriteShape.replace (u := { t with wait := WaitAgent }) _ (WriteShape.upd _ (hm.emit _) rfl rfl rfl) ?_
    rfl rfl rfl rfl rfl
  simp only [putTask, emit_eq]
  rw [hi']

/-- A member's entry at a step place writes no task: what `q` kept, it keeps. -/
theorem WriteShape.enterMember {st q : Stepping} {k : Nat} {t : Task} (u : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) {fresh : Bool}
    (h : WriteShape st q k t)
    (hp : isStepPlace u p = true) :
    WriteShape st (Workflow.enterMember q u p mb c reason told fa fd fresh) k t := by
  have hm' : ((stepAt u p).1.phase == Merging) = false := by simpa using (isStepPlace_eq_true hp).2.2
  unfold Workflow.enterMember
  dsimp only [Id.run, pure, bind]
  split
  · split <;> write_shape h
  · split
    · repeat' split
      all_goals write_shape h
    · unfold enterReady
      simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals try simp only [Id.run_pure]
      all_goals write_shape h

theorem WriteShape.enterMembers {st : Stepping} {k : Nat} {t : Task} (u : Task) (mb : Bool) (c : Handoff)
    (reason : String) {fresh : Bool} :
    ∀ (ps : List Int64) (q : Stepping) (told : Notice), WriteShape st q k t → (∀ p ∈ ps, isStepPlace u p = true) →
      WriteShape st (Workflow.enterMembers q u mb c reason ps told fresh) k t
  | [], _, _, h, _ => h
  | p :: ps, q, told, h, hp => by
    simp only [Workflow.enterMembers]
    exact WriteShape.enterMembers u mb c reason ps _ default
      (WriteShape.enterMember u p mb c reason told false default h (hp p List.mem_cons_self))
      (fun x hx => hp x (List.mem_cons_of_mem _ hx))

/-- A group's entry writes the task at its id's index, keeping its id, place and line. -/
theorem WriteShape.enterGroup (q : Stepping) (u : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hu : isStepPlace u u.«at» = true) {fresh : Bool} :
    WriteShape q (Workflow.enterGroup q u mb c reason ended fresh) (taskIndex q.s.tasks u.id).1 u := by
  let k := (taskIndex q.s.tasks u.id).1
  let B := endGroupEntryRuns q u ((groupOf u).getLastD u.«at»)
  let W := { u with groupTaken := [], groupReturnTo := 0 }
  have h := Rows.endGroupEntryRuns_frame q u ((groupOf u).getLastD u.«at»)
  have ht : B.s.tasks = q.s.tasks := congrArg (·.s.tasks) h.stepping
  have hB : WriteShape q B k u :=
    ⟨congrArg (·.s.applied) h.stepping, congrArg (·.s.movedAt) h.stepping, Or.inl ht, h.append⟩
  have hW : WriteShape q { B with s.tasks := putTask B.s.tasks k W } k u :=
    WriteShape.replace _ hB rfl rfl rfl rfl rfl rfl
  have hk : (taskIndex B.s.tasks u.id).1 = k := by rw [ht]
  unfold Workflow.enterGroup
  dsimp only
  rw [hk]
  exact WriteShape.enterMembers _ mb c reason _ _ _
    (WriteShape.mootAgentTask _ _ hW) (fun p hp => mem_groupOf_isStepPlace (t := u) hu hp)

/-- `q` kept the task at `k` to `t`'s id, place and line, so does any state written from it. -/
theorem WriteShape.getD {st q : Stepping} {k : Nat} {t : Task} (h : WriteShape st q k t)
    (hput : (st.s.tasks.getD k default).id = t.id ∧ (st.s.tasks.getD k default).«at» = t.«at» ∧
      (st.s.tasks.getD k default).line = t.line) :
    (q.s.tasks.getD k default).id = t.id ∧ (q.s.tasks.getD k default).«at» = t.«at» ∧
      (q.s.tasks.getD k default).line = t.line := by
  obtain ⟨-, -, h3, -⟩ := h
  rcases h3 with h3 | ⟨u, h3, hu1, hu2, hu3⟩
  · rw [h3]
    exact hput
  · rw [h3]
    by_cases hk : k < st.s.tasks.length
    · rw [getD_set_self hk]
      exact ⟨hu1, hu2, hu3⟩
    · rw [List.set_eq_of_length_le (by omega)]
      exact hput

theorem WriteShape.compose {st q p : Stepping} {k : Nat} {t u : Task} (h1 : WriteShape st q k t)
    (h2 : WriteShape q p k u) (hu : u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) : WriteShape st p k t := by
  obtain ⟨a1, b1, c1, m1, e1⟩ := h1
  obtain ⟨a2, b2, c2, m2, e2⟩ := h2
  refine ⟨a2.trans a1, b2.trans b1, ?_, m1 ++ m2, by rw [e2, e1, List.append_assoc]⟩
  rcases c2 with c2 | ⟨v, c2, hv1, hv2, hv3⟩
  · rw [c2]
    exact c1
  · refine Or.inr ⟨v, ?_, hv1.trans hu.1, hv2.trans hu.2.1, hv3.trans hu.2.2⟩
    rw [c2]
    rcases c1 with c1 | ⟨w, c1, -, -, -⟩
    · rw [c1]
    · rw [c1, List.set_set]

/-- `enter` holds the start, writing `t` at its index, or then enters the task it reloads from that index. -/
theorem enter_parts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) :
    ∃ st' : Stepping, WriteShape st st' (taskIndex st.s.tasks t.id).1 t ∧
      (taskIndex st'.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 ∧
      (WriteShape st (enter st t mb c reason ended fresh) (taskIndex st.s.tasks t.id).1 t ∨
        WriteShape st' (enter st t mb c reason ended fresh)
          (taskIndex st'.s.tasks (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default).id).1
          (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default)) := by
  obtain ⟨ra, rows, hf⟩ := clearSignOff_forget_eq st t
  have h : WriteShape st (holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended).2
      (taskIndex st.s.tasks t.id).1 t := by
    rw [hf]
    exact holdsStart_shape _ t mb c reason ended
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = r at h ⊢
  have hidx := EnterShape.index h
  obtain ⟨b, st'⟩ := r
  refine ⟨st', h, hidx, ?_⟩
  cases b <;> dsimp only at h hidx ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    right
    generalize st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default = t'
    have h0 := WriteShape.refl st' (taskIndex st'.s.tasks t'.id).1 t'
    by_cases hgrp : (grouped t' && isStepPlace t' t'.«at») = true
    · rw [ite_eq_left hgrp]
      exact WriteShape.enterGroup st' t' mb c reason ended ((Bool.and_eq_true _ _).mp hgrp).2
    rw [ite_eq_right hgrp]
    by_cases haccept : ((stepAt t' t'.«at»).1.phase == Accepting) = true
    · rw [ite_eq_left haccept]
      dsimp only [Id.run, pure]
      write_shape h0
    · rw [ite_eq_right haccept]
      by_cases hbusy : agentBusy st'.s t' (stepAt t' t'.«at»).1 (claimOf st'.s t' t'.«at») = true
      · rw [ite_eq_left hbusy]
        dsimp only [Id.run, pure]
        split <;>
        · apply WriteShape.tellEnded
          apply WriteShape.waitAgent
          write_shape h0
      · rw [ite_eq_right hbusy]
        unfold enterReady
        simp only [Bool.not_false, ↓reduceIte, ite_true]
        dsimp only [Id.run, pure, bind]
        repeat' split
        all_goals try simp only [Id.run_pure]
        all_goals first
          | (with_reducible apply WriteShape.takeMerge; write_shape h0)
          | write_shape h0
  · simp only [ite_true]
    left
    exact WriteShape.rememberHeldRetroAgent _ h

/-- What `enter` keeps whatever the task at `t`'s index: the applied keys and `movedAt`, its effects appended. -/
theorem enter_append (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) :
    (enter st t mb c reason ended fresh).s.applied = st.s.applied ∧
      (enter st t mb c reason ended fresh).s.movedAt = st.s.movedAt ∧
      ∃ m, (enter st t mb c reason ended fresh).effects = st.effects ++ m := by
  obtain ⟨st', h1, -, h2 | h2⟩ := enter_parts st t mb c reason ended fresh
  · obtain ⟨a, b, -, m, e⟩ := h2
    exact ⟨a, b, m, e⟩
  · obtain ⟨a1, b1, -, m1, e1⟩ := h1
    obtain ⟨a2, b2, -, m2, e2⟩ := h2
    exact ⟨a2.trans a1, b2.trans b1, m1 ++ m2, by rw [e2, e1, List.append_assoc]⟩

/-- What `enter st t` writes, where the task at `t`'s index already has `t`'s id, place and line (each caller puts
`t` there first): at most that task, with them kept. -/
theorem enter_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hput : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at» ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).line = t.line) :
    EnterShape st (enter st t mb c reason ended) t := by
  obtain ⟨st', h1, hidx, h2 | h2⟩ := enter_parts st t mb c reason ended
  · exact h2
  · have hu := WriteShape.getD h1 hput
    rw [hidx] at h2
    rw [hu.1, hidx] at h2
    exact WriteShape.compose h1 h2 hu

/-! ## `enter` keeps whether the plan attests -/

theorem emit_attests (q : Stepping) (e : Effect) : (emit q e).2.s.attests = q.s.attests := rfl

theorem owe_attests (q : Stepping) (kind : EffectKind) (o : Owe) : (owe q kind o).s.attests = q.s.attests :=
  rfl

theorem tellEnded_attests (q : Stepping) (ended : Notice) : (tellEnded q ended).s.attests = q.s.attests := by
  unfold tellEnded
  split <;> rfl

theorem mootOwed_attests (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed q m by_).s.attests = q.s.attests := by
  simp only [mootOwed_eq]

theorem forgetRunningAgent_attests (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq q task
  rw [h]

theorem takeMerge_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge q t step claim ended).s.attests = q.s.attests := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, emit_attests, tellEnded_attests, forgetRunningAgent_attests]

theorem holdsStart_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (ended : Notice) :
    (holdsStart st t mb c r ended).2.s.attests = st.s.attests := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | rfl
    | simp only [Id.run_pure, emit_attests, tellEnded_attests]

theorem rememberRunningAgent_attests (q : Stepping) (u : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q u step claim).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q u step claim
  rw [h]

theorem rememberHeldRetroAgent_attests (q : Stepping) (task : String) :
    (rememberHeldRetroAgent q task).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq q task
  rw [h]

theorem mootAgentTask_attests (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.attests = q.s.attests := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq q task by_
  rw [h]

theorem mootAgentMember_attests (q : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember q task place by_).s.attests = q.s.attests := by
  obtain ⟨ws, L, m, h⟩ := mootAgentMember_eq q task place by_
  rw [h]

theorem waitAgent_attests (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent q t step start since).s.attests = q.s.attests := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, emit_attests, mootAgentTask_attests]

theorem waitMember_attests (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : (waitMember q t place step start since).s.attests = q.s.attests :=
  (rfl : (waitMember q t place step start since).s.attests =
    (mootAgentMember q t.id place Core.EntrySuperseded).s.attests).trans
    (mootAgentMember_attests q t.id place Core.EntrySuperseded)

set_option backward.split false in
theorem enterReady_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) {fresh : Bool} :
    (enterReady q t step claim mb c reason n fromAgent failed fresh).s.attests = q.s.attests := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals simp only [Id.run, pure, bind, emit_attests, tellEnded_attests, takeMerge_attests, owe_attests,
    mootOwed_attests, mootAgentTask_attests, mootAgentMember_attests, rememberRunningAgent_attests]

set_option backward.split false in
theorem enterMember_attests (q : Stepping) (u : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) {fresh : Bool} :
    (enterMember q u p mb c reason told fa fd fresh).s.attests = q.s.attests := by
  unfold enterMember
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals simp only [Id.run, pure, bind, emit_attests, tellEnded_attests, mootOwed_attests, waitMember_attests,
    mootAgentMember_attests, enterReady_attests]

theorem enterMembers_attests (u : Task) (mb : Bool) (c : Handoff) (reason : String) {fresh : Bool} :
    ∀ (ps : List Int64) (q : Stepping) (told : Notice),
      (enterMembers q u mb c reason ps told fresh).s.attests = q.s.attests
  | [], _, _ => rfl
  | p :: ps, q, told => by
    simp only [enterMembers]
    rw [enterMembers_attests u mb c reason ps _ default, enterMember_attests]

theorem enterGroup_attests (q : Stepping) (u : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    {fresh : Bool} : (enterGroup q u mb c reason n fresh).s.attests = q.s.attests := by
  unfold enterGroup
  dsimp only
  rw [enterMembers_attests, mootAgentTask_attests]
  exact Rows.endGroupEntryRuns_attests _ _ _

set_option backward.split false in
theorem enter_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) : (enter st t mb c reason n fresh).s.attests = st.s.attests := by
  have h := holdsStart_attests (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason n
  rw [clearSignOff_attests, forgetRunningAgent_attests] at h
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason n = r at h ⊢
  obtain ⟨b, st'⟩ := r
  cases b <;> dsimp only [Id.run, pure, bind] at h ⊢
  · rw [← h]
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals simp only [Id.run, pure, bind, emit_attests, tellEnded_attests, takeMerge_attests, owe_attests,
      mootOwed_attests, waitAgent_attests, enterReady_attests, enterGroup_attests]
  · simp only [↓reduceIte, ite_true]
    rw [rememberHeldRetroAgent_attests]
    exact h

/-! ## One pass of the loop that returns the failed inputs -/

theorem waitAttestation_shape (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    (waitAttestation st ti).s.applied = st.s.applied ∧ (waitAttestation st ti).s.movedAt = st.s.movedAt ∧
    (∃ l, (waitAttestation st ti).effects = st.effects ++ l) ∧
    (waitAttestation st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ((waitAttestation st ti).s.tasks.getD ti default).wait = WaitAttestation ∧
    ((waitAttestation st ti).s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    ∀ j, j ≠ ti → (waitAttestation st ti).s.tasks.getD j default = st.s.tasks.getD j default := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · refine ⟨rfl, rfl, ⟨_, rfl⟩, ids_set rfl, ?_, ?_, fun j hj => getD_set_ne (Ne.symm hj)⟩
    · simp only [putTask, getD_set_self hi]
    · simp only [putTask, getD_set_self hi]
  · rename_i h
    refine ⟨rfl, rfl, ⟨[], by simp⟩, rfl, ?_, rfl, fun _ _ => rfl⟩
    simpa using h

/-- What one pass that returns the failed input `id` writes: the task at `k` becomes one of `id`'s
id, at the last implementing place of the task that stood there, on the same line. -/
def ReturnStep (q r : Stepping) (k : Nat) (id : String) : Prop :=
  r.s.applied = q.s.applied ∧ r.s.movedAt = q.s.movedAt ∧ (∃ m, r.effects = q.effects ++ m) ∧
    ∃ w, r.s.tasks = q.s.tasks.set k w ∧ w.id = id ∧
      w.«at» = lastImplementation (q.s.tasks.getD k default) ∧ w.line = (q.s.tasks.getD k default).line

theorem ReturnStep.keep {q r : Stepping} {k j : Nat} {id : String}
    (h : ReturnStep q r k id) (hne : k ≠ j) :
    r.s.tasks.getD j default = q.s.tasks.getD j default := by
  obtain ⟨_, _, _, w, hw, _⟩ := h
  rw [hw, getD_set_ne hne]

theorem ReturnStep.emits {q X : Stepping} {k : Nat} {id : String} (l : List Effect) (h : ReturnStep q X k id) :
    ReturnStep q (Id.run (forIn l X fun e p => pure (ForInStep.yield (emit p e).2))) k id := by
  refine forIn_invariant l X _ (fun p => ReturnStep q p k id) h ?_
  intro e p hp
  show ReturnStep q (emit p e).2 k id
  obtain ⟨h1, h2, ⟨m, h3⟩, h4⟩ := hp
  exact ⟨h1, h2, ⟨m ++ [{ e with id := p.s.lastEffect + 1 }], by simp [emit, h3]⟩, h4⟩

/-- A pass that returns `id` from the stepping its leaving (`leftFrom`) wrote returns it from the stepping before: the
leaving writes only Owed, LastEffect and the moots it appends. -/
theorem ReturnStep.of_left {q r : Stepping} {k : Nat} {id : String} {ow : List Owed} {L : Core.EffectID}
    {m : List Effect}
    (h : ReturnStep { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m } r k id) :
    ReturnStep q r k id := by
  obtain ⟨h1, h2, ⟨m', h3⟩, h4⟩ := h
  exact ⟨h1, h2, ⟨m ++ m', by rw [h3, List.append_assoc]⟩, h4⟩

theorem returnStep_shape {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id)) (input : Task)
    (c : Handoff) (why : FailedInput) {place : Int64}
    (hid : input.id = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).id)
    (hat : input.«at» = lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
    (hl : input.line = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).line) :
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input } input true c "" default
    let X : Stepping := { p with effects := oweFailedFrom p.effects q.effects.length id place why }
    ReturnStep q (markAgentWait X q.effects.length id place why) (taskIndex q.s.tasks id).1 id := by
  intro p X
  obtain ⟨-, hlt, hgid⟩ := taskIndex_found hfound
  obtain ⟨wsm, hwm⟩ := markAgentWait_eq X q.effects.length id (place := place) why
  rw [hwm]
  have hidx : (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 =
      (taskIndex q.s.tasks id).1 := by
    rw [hid, hgid]
    exact taskIndex_replace_first q.s.tasks id input (hid.trans hgid)
  have hput : ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).id = input.id ∧
      ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).«at» = input.«at» ∧
      ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).line = input.line := by
    rw [hidx, putTask, getD_set_self hlt]
    exact ⟨rfl, rfl, rfl⟩
  obtain ⟨ha, hm, ht, m1, he⟩ := enter_shape { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input }
    input true c "" default hput
  obtain ⟨m, hm'⟩ := oweFailedFrom_prefix
    (enter { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input } input true c "" default).effects
    q.effects.length id (place := place) why
  refine ⟨ha, hm, ⟨m, ?_⟩, ?_⟩
  · show oweFailedFrom _ _ _ _ _ = _
    rw [hm', he]
    simp
  · rcases ht with ht | ⟨u, ht, hu, hua, hul⟩
    · exact ⟨input, ht, hid.trans hgid, hat, hl⟩
    · refine ⟨u, ?_, hu.trans (hid.trans hgid), hua.trans hat, hul.trans hl⟩
      rw [ht]
      show (putTask q.s.tasks _ input).set _ u = _
      rw [hidx, putTask, List.set_set]

/-! ## The return -/

/-- What the loop keeps from its start `ts`: the applied keys, `movedAt`, the ids, every task whose
id is none of `L`, and the effects so far. -/
def ReturnShape (st : Stepping) (ts : List Task) (L : List String) (q : Stepping) : Prop :=
  q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = ts.map (·.id) ∧
    (∀ j, (∀ id ∈ L, (ts.getD j default).id ≠ id) → q.s.tasks.getD j default = ts.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m

theorem returnShape_step {st q r : Stepping} {ts : List Task} {L : List String} {id : String}
    (hq : ReturnShape st ts L q) (hL : id ∈ L) (hf : id ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r := by
  obtain ⟨qa, qm, qids, qo, m0, qe⟩ := hq
  obtain ⟨ra, rm, ⟨m1, re⟩, w, rt, wid, -, -⟩ := hr
  have hfq : id ∈ q.s.tasks.map (·.id) := qids ▸ hf
  obtain ⟨-, -, hgid⟩ := taskIndex_found hfq
  refine ⟨ra.trans qa, rm.trans qm, ?_, ?_, m0 ++ m1, by rw [re, qe, List.append_assoc]⟩
  · rw [rt, ids_set (wid.trans hgid.symm), qids]
  · intro j hj
    have hne : (taskIndex q.s.tasks id).1 ≠ j := by
      intro hij
      apply hj id hL
      rw [← hij, ← getD_id_of_ids qids]
      exact hgid
    rw [rt, getD_set_ne hne]
    exact qo j hj

/-- The loop starts where the tells leave the state: they write no task. -/
theorem returnTells_shape (st : Stepping) (ti : Nat) (t : Task) (l L : List String) (hi : ti < st.s.tasks.length) :
    ReturnShape st (waitAttestation st ti).s.tasks L (Id.run (forIn l (waitAttestation st ti) fun id p =>
      pure (ForInStep.yield (tellInputHead p id
        (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))) := by
  obtain ⟨wa, wm, ⟨l0, we⟩, -, -, -, -⟩ := waitAttestation_shape st ti hi
  obtain ⟨ht, hap, -, -, hmv, -, m, hm, -⟩ := returnAttested_tells (waitAttestation st ti) t l
  exact ⟨hap.trans wa, hmv.trans wm, congrArg (List.map (·.id)) ht, fun j _ => congrArg (·.getD j default) ht,
    l0 ++ m, hm.trans (by rw [we, List.append_assoc])⟩

theorem returns_of_shape {st q : Stepping} {ti : Nat} {L : List String} (hi : ti < st.s.tasks.length)
    (hti : q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    (h : ReturnShape st (waitAttestation st ti).s.tasks L q) :
    q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (q.s.tasks.getD ti default).wait = WaitAttestation ∧
    (q.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ L, (st.s.tasks.getD j default).id ≠ id) →
      q.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m := by
  obtain ⟨-, -, -, wids, wwait, wat, wj⟩ := waitAttestation_shape st ti hi
  obtain ⟨qa, qm, qids, qo, qe⟩ := h
  refine ⟨qa, qm, qids.trans wids, hti ▸ wwait, hti ▸ wat, ?_, qe⟩
  intro j hj hL
  rw [qo j fun id hid => by rw [wj j hj]; exact hL id hid, wj j hj]

/-- The two guards `returnAttested` passes on a non-implementing task whose step attests inputs, one
of which failed. -/
theorem returnAttested_guards {st : Stepping} {ti : Nat} (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ []) :
    (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = false ∧
    ((failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry).length == 0) =
      false := by
  have hl : ((attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) =
      false := by
    simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
    exact hin
  refine ⟨by simp only [ha, himp, hl, Bool.not_true, Bool.or_self, Bool.false_or], ?_⟩
  simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
  exact hf

theorem returnShape_keep {st q r : Stepping} {ts : List Task} {L : List String} {id : String} {ti : Nat}
    {T : Task} (hq : ReturnShape st ts L q ∧ q.s.tasks.getD ti default = T) (hL : id ∈ L)
    (hf : id ∈ ts.map (·.id)) (hne : (taskIndex q.s.tasks id).1 ≠ ti)
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r ∧ r.s.tasks.getD ti default = T :=
  ⟨returnShape_step hq.1 hL hf hr, (ReturnStep.keep hr hne).trans hq.2⟩

abbrev failedFor (st : Stepping) (ti : Nat) : List String :=
  let t := st.s.tasks.getD ti default
  failedInputs st.s t t.«at» (entryRun st.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.entry

/-- The failed inputs of the task at `ti` whose failed head the tasks that need them are told: each failed input whose
work is not on main (`onMain`), as `returnAttested` reads it after the task waits for attestation (main's
`returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
abbrev toldFor (st : Stepping) (ti : Nat) : List String :=
  (failedFor st ti).filter fun id => !onMain (taskOf (waitAttestation st ti).s.tasks id).1

def failedTells (st : Stepping) (t : Task) (l : List String) : Stepping :=
  Id.run (forIn l st fun id p => pure (ForInStep.yield (tellInputHead p id
    (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
    (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))

/-- The failed input `id` moved back to its last implementing place. -/
def returnedInput (s : State) (id : String) : Task :=
  let input := s.tasks.getD (taskIndex s.tasks id).1 default
  { input with «at» := lastImplementation input, state := TaskRunning, wait := "", pass := input.pass + 1 }

def returnWhy (s : State) (t : Task) (row : Row) (id : String) : FailedInput :=
  { task := t.id, place := t.«at», input := id,
    head := (s.tasks.getD (taskIndex s.tasks id).1 default).passedHead,
    reviewHead := row.decision.head, reviewBody := row.decision.body }

/-- One pass of `returnInputs`' loop for the failed input `id`: an input that is not revocable (its steps did not
pass, or its work is on main by its own pull request) or has no implementing place stays; else it returns as
`returnInput` returns it. -/
def returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) : Stepping :=
  let input := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
  if !revocable input || lastImplementation input == 0 then st
  else
    let q := leftFrom st input (lastImplementation input)
    let moved := returnedInput st.s id
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
      carried "" default
    markAgentWait { p with
      effects := oweFailedFrom p.effects q.effects.length id (lastImplementation input) (returnWhy st.s t row id) }
      q.effects.length id (lastImplementation input) (returnWhy st.s t row id)

set_option backward.split false in
/-- Returning an input leaves the current take and the carried reports available to the next input. -/
theorem returnInputStep_context (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) :
    (returnInputStep st t row carried id).group = st.group ∧
      (returnInputStep st t row carried id).carry = st.carry := by
  let ctx := fun q : Stepping => (q.group, q.carry)
  have mkK (q : Stepping) (s : State) (effects : List Effect) (at' : Core.Time) :
      ctx { s, effects, «at» := at', group := q.group, carry := q.carry } = ctx q := rfl
  have emitK (q : Stepping) (f : Effect) : ctx (emit q f).2 = ctx q := rfl
  have tellK (q : Stepping) (n : Notice) : ctx (tellEnded q n) = ctx q := by
    unfold tellEnded
    split <;> rfl
  have oweK (q : Stepping) (k : EffectKind) (o : Owe) : ctx (owe q k o) = ctx q := rfl
  have mootK (q : Stepping) (p : Owed → Bool) (b : Core.Withdrawal) : ctx (mootOwed q p b) = ctx q := by
    rw [mootOwed_eq]
  have taskK (q : Stepping) (id : String) (b : Core.Withdrawal) : ctx (mootAgentTask q id b) = ctx q := by
    obtain ⟨_, _, _, h⟩ := mootAgentTask_eq q id b
    rw [h]
  have memberK (q : Stepping) (id : String) (p : Int64) (b : Core.Withdrawal) :
      ctx (mootAgentMember q id p b) = ctx q := by
    obtain ⟨_, _, _, h⟩ := mootAgentMember_eq q id p b
    rw [h]
  have runningK (q : Stepping) (u : Task) (sp : LineStep) (claim : String) :
      ctx (rememberRunningAgent q u sp claim) = ctx q := by
    obtain ⟨_, h⟩ := rememberRunningAgent_eq q u sp claim
    rw [h]
  have forgetK (q : Stepping) (task : String) : ctx (forgetRunningAgent q task) = ctx q := by
    obtain ⟨_, h⟩ := forgetRunningAgent_eq q task
    rw [h]
  have mergeK (q : Stepping) (u : Task) (sp : LineStep) (claim : String) (n : Notice) :
      ctx (takeMerge q u sp claim n) = ctx q := by
    unfold takeMerge
    simp only [Id.run_pure, Id.run_bind, emitK, tellK, forgetK, mkK]
  have readyK (q : Stepping) (u : Task) (sp : LineStep) (claim : String) (mb : Bool) (c : Handoff)
      (reason : String) (n : Notice) (fa : Bool) (failed : FailedInput) :
      ctx (enterReady q u sp claim mb c reason n fa failed) = ctx q := by
    unfold enterReady
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals first
      | rfl
      | simp only [Id.run, pure, bind, emitK, tellK, mergeK, oweK, mootK, taskK, memberK, runningK, mkK]
  have waitMemberK (q : Stepping) (u : Task) (p : Int64) (sp : LineStep) (o : Owe) (since : Core.Time) :
      ctx (waitMember q u p sp o since) = ctx q :=
    (rfl : ctx (waitMember q u p sp o since) = ctx (mootAgentMember q u.id p Core.EntrySuperseded)).trans
      (memberK q u.id p Core.EntrySuperseded)
  have enterMemberK (q : Stepping) (u : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
      ctx (enterMember q u p mb c reason n false default) = ctx q := by
    unfold enterMember
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals first
      | rfl
      | simp only [Id.run, pure, bind, emitK, tellK, mootK, memberK, waitMemberK, readyK, mkK]
  have membersK (u : Task) (mb : Bool) (c : Handoff) (reason : String) (ps : List Int64) :
      ∀ (q : Stepping) (n : Notice), ctx (enterMembers q u mb c reason ps n) = ctx q := by
    induction ps with
    | nil => intros; rfl
    | cons p ps ih =>
      intro q n
      simp only [enterMembers, ih, enterMemberK]
  have groupK (q : Stepping) (u : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
      ctx (enterGroup q u mb c reason n) = ctx q := by
    unfold enterGroup
    dsimp only
    rw [membersK, taskK]
    change ctx (endGroupEntryRuns q u ((groupOf u).getLastD u.«at»)) = ctx q
    let f := Rows.endGroupEntryRuns_frame q u ((groupOf u).getLastD u.«at»)
    refine (congrArg ctx f.stepping).trans ?_
    rfl
  have holdsK (q : Stepping) (u : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
      ctx (holdsStart q u mb c reason n).2 = ctx q := by
    unfold holdsStart holdRetro awaitChildren
    simp only [Id.run_pure, Id.run_bind]
    repeat' split
    all_goals first | rfl | simp only [Id.run_pure, emitK, tellK, mkK]
  have waitK (q : Stepping) (u : Task) (sp : LineStep) (o : Owe) (since : Core.Time) :
      ctx (waitAgent q u sp o since) = ctx q := by
    unfold waitAgent
    simp only [Id.run_pure, Id.run_bind, emitK, taskK, mkK]
  have enterK (q : Stepping) (u : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
      ctx (enter q u mb c reason n) = ctx q := by
    have h := holdsK (forgetRunningAgent q u.id) u mb c reason n
    obtain ⟨_, hf⟩ := forgetRunningAgent_eq q u.id
    have hb : ctx (forgetRunningAgent q u.id) = ctx q := by rw [hf]
    rw [hb] at h
    unfold enter
    simp only [Id.run_pure, Id.run_bind]
    generalize holdsStart (forgetRunningAgent q u.id) u mb c reason n = out at h ⊢
    obtain ⟨b, Q⟩ := out
    cases b <;> dsimp only [Id.run, pure, bind] at h ⊢
    · rw [← h]
      simp only [Bool.false_eq_true, ↓reduceIte]
      repeat' split
      all_goals simp only [Id.run, pure, bind, tellK, mootK, waitK, readyK, groupK, mkK]
    · simp only [↓reduceIte, ite_true]
      obtain ⟨_, hk⟩ := rememberHeldRetroAgent_eq Q u.id
      rw [hk]
      exact h
  have key : ctx (returnInputStep st t row carried id) = ctx st := by
    unfold returnInputStep
    dsimp only
    split
    · rfl
    · let k := (taskIndex st.s.tasks id).1
      let input := st.s.tasks.getD k default
      let place := lastImplementation input
      let q := leftFrom st input place
      let u := returnedInput st.s id
      let p := enter { q with s.tasks := putTask q.s.tasks k u } u true carried "" default
      let reason := returnWhy st.s t row id
      let prep := { p with effects := oweFailedFrom p.effects q.effects.length id place reason }
      change ctx (markAgentWait prep q.effects.length id place reason) = ctx st
      obtain ⟨_, hm⟩ := markAgentWait_eq prep q.effects.length id (place := place) reason
      rw [hm]
      change ctx (enter { q with s.tasks := putTask q.s.tasks k u } u true carried "" default) = ctx st
      rw [enterK]
      change ctx (leftFrom st input place) = ctx st
      obtain ⟨_, _, _, hl, -⟩ := leftFrom_eq st input place
      rw [hl]
  exact ⟨congrArg Prod.fst key, congrArg Prod.snd key⟩

/-- info: 'Workflow.returnInputStep_context' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputStep_context

def returnInputTrace (st : Stepping) (t : Task) (row : Row) (carried : Handoff) :
    List String → List (String × List Effect × List Effect) × Stepping
  | [] => ([], st)
  | id :: ids =>
    let next := returnInputStep st t row carried id
    let rest := returnInputTrace next t row carried ids
    ((id, st.effects, next.effects) :: rest.1, rest.2)

theorem returnInputTrace_inputs (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    ((returnInputTrace st t row carried ids).1.map Prod.fst) = ids := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [returnInputTrace, ih]

theorem returnInputTrace_loop (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).2 =
      Id.run (forIn ids st fun id p =>
        pure (ForInStep.yield (returnInputStep p t row carried id))) := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [returnInputTrace, List.forIn_cons, ih]

/-- Each input's effects before its pass are the previous input's after, from the first state's to
the last's. -/
theorem returnInputTrace_chain (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).1.map (·.2.1) ++
        [(returnInputTrace st t row carried ids).2.effects] =
      st.effects :: (returnInputTrace st t row carried ids).1.map (·.2.2) := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp only [returnInputTrace, List.map_cons, List.cons_append, ih]

theorem returnInputStep_skipped (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = true) :
    returnInputStep st t row carried id = st := by
  simp only [returnInputStep, Id.run_bind, Id.run_pure, h, ↓reduceIte]

theorem returnInputStep_moved (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInputStep st t row carried id =
      let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
        (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
      let moved := returnedInput st.s id
      let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
        carried "" default
      markAgentWait { p with
        effects := oweFailedFrom p.effects q.effects.length id
          (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) (returnWhy st.s t row id) }
        q.effects.length id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
        (returnWhy st.s t row id) := by
  simp only [returnInputStep, h, Bool.false_eq_true, ↓reduceIte]

theorem forIn_congr_body {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by
  have hfg : f = g := funext fun a => funext fun b => h a b
  rw [hfg]

/-- The copy's `returnInput` of a revocable input is `returnInputStep`'s return of it. -/
theorem returnInput_returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
        (returnWhy st.s t row id) carried =
      returnInputStep st t row carried id := by
  rw [returnInputStep_moved st t row carried id h]
  unfold returnInput returnedInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep]

/-- The return of the task `id` to its last implementing place, carrying `why`, as `returnInputStep` writes a return:
the withdrawal of the place it leaves, the entry of the moved task, the failure written into its owe, then the search
for its start. The settle's last pass (`returnLacking`) returns each task so. -/
def returnMoved (st : Stepping) (id : String) (why : FailedInput) : Stepping :=
  let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
    (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
  let moved := returnedInput st.s id
  let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true default ""
    default
  markAgentWait { p with
    effects := oweFailedFrom p.effects q.effects.length id
      (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why }
    q.effects.length id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why

theorem returnInput_moved (st : Stepping) (id : String) (why : FailedInput) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why default =
      returnMoved st id why := by
  unfold returnInput returnMoved returnedInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep]

/-- The task `returnLacking`'s pass over `t` reads in the stepping `p`: the one of `t`'s id. -/
abbrev lackingTask (p : Stepping) (t : Task) : Task := p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default

/-- The read of whether only merges of main lead from `head` to the head the task's own pull request holds
(`readForward`): nothing where the step asked it already, else one effect of its kind. -/
theorem readForward_eq (st : Stepping) (t : Task) (head : String) :
    readForward st t head = st ∨ ∃ f : Effect, readForward st t head = (emit st f).2 ∧ f.kind = EffectReadForward := by
  unfold readForward
  dsimp only
  split
  · exact Or.inl rfl
  · exact Or.inr ⟨_, rfl, rfl⟩

/-- A property every emit keeps, `readForward` keeps. -/
theorem readForward_of {P : Stepping → Prop} {st : Stepping} (h : P st)
    (he : ∀ f : Effect, f.kind = EffectReadForward → P (emit st f).2) (t : Task) (head : String) :
    P (readForward st t head) := by
  rcases readForward_eq st t head with e | ⟨f, e, hk⟩
  · rw [e]; exact h
  · rw [e]; exact he f hk

/-- `readForward` writes no task. -/
theorem readForward_tasks (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.tasks = st.s.tasks :=
  readForward_of (P := fun x => x.s.tasks = st.s.tasks) rfl (fun _ _ => rfl) t head

/-- `readForward` writes no row. -/
theorem readForward_rows (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.rows = st.s.rows :=
  readForward_of (P := fun x => x.s.rows = st.s.rows) rfl (fun _ _ => rfl) t head

/-- One pass of `returnLacking`'s loop: the task `t` returned by `returnMoved` where the pass returns it and it has an
implementing place, or held by `waitVerifying` when a task of `s0` verifies; else rejoined by `rejoinAttester` where
its line is nonempty, which also holds the task while another verifies; else, where its pass waits for the read of
whether only merges of main lead from its head to its pull request's head (`forwardWaits`), that read is asked
(`readForward`). An empty line cannot be rejoined, so it may ask the read. -/
def lackingStep (s0 : State) (t : Task) (p : Stepping) : Stepping :=
  if (returnsLacking s0 t && lastImplementation (lackingTask p t) != 0) = true then
    if aTaskVerifies s0.tasks = true then waitVerifying p (taskIndex p.s.tasks t.id).1
    else returnMoved p t.id (lackingWhy s0 t (lackingTask p t))
  else if (rejoinsUnread s0 t && !(lackingTask p t).line.isEmpty) = true then rejoinAttester p (taskIndex p.s.tasks t.id).1
  else if (forwardWaits s0 t).2 = true then readForward p t (forwardWaits s0 t).1
  else p

theorem returnLacking_eq (st : Stepping) :
    returnLacking st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.tasks st fun t p => pure (ForInStep.yield (lackingStep st.s t p))) := by
  unfold returnLacking
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_body _ _ fun t p => ?_)
    unfold lackingStep
    split
    · split
      · rfl
      · rw [← returnInput_moved]
    · split
      · rfl
      · split <;> rfl

/-- The return of the failed inputs, where some input failed and no task verifies, is their returns in turn after the
tells of the inputs not on main (`toldFor`). While a task verifies the inputs are held instead
(`returnAttested_held_trace`). -/
theorem returnAttested_input_trace (st : Stepping) (ti : Nat) (carried : Handoff)
    (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) (hv : aTaskVerifies st.s.tasks = false) :
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
    let first := failedTells (waitAttestation st ti) t (toldFor st ti)
    (returnAttested st ti carried).2 =
      (returnInputTrace first t row carried (failedFor st ti)).2 := by
  obtain ⟨hg, hfe⟩ := returnAttested_guards ha himp hin hf
  unfold returnAttested returnAttestedAt returnInputs
  simp only [Id.run_pure, Id.run_bind, hg, hfe, hv, Bool.false_eq_true, ↓reduceIte]
  rw [returnInputTrace_loop]
  unfold failedTells
  refine congrArg Id.run (forIn_congr_body _ _ fun id p => ?_)
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p _ _ _ id hc]
    simp only [hc, ↓reduceIte]
  · rw [← returnInput_returnInputStep p _ _ _ id (Bool.of_not_eq_true hc)]
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rfl

/-- **The hold of the failed inputs**: where some input failed and a task verifies, the failure leaves the task waiting
for its attestation after the tells, and each failed input `returnInputs` would return stays where it stands
(`holdInputs`): nothing returns an input while a task verifies (LEGION's rule and ruling (a)). -/
theorem returnAttested_held_trace (st : Stepping) (ti : Nat) (carried : Handoff)
    (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) (hv : aTaskVerifies st.s.tasks = true) :
    (returnAttested st ti carried).2 =
      holdInputs (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
        (failedFor st ti) := by
  obtain ⟨hg, hfe⟩ := returnAttested_guards ha himp hin hf
  unfold returnAttested returnAttestedAt
  simp only [Id.run_pure, Id.run_bind, hg, hfe, hv, ↓reduceIte]
  unfold failedTells
  rfl

/-- A property every hold of one task keeps (`waitVerifying`) holds of the hold of the inputs: it writes nothing else. -/
theorem holdInputs_inv (P : Stepping → Prop) (hw : ∀ x ti, P x → P (waitVerifying x ti)) :
    ∀ (ids : List String) (st : Stepping), P st → P (holdInputs st ids)
  | [], _, h => h
  | _ :: ids, st, h => by
    unfold holdInputs
    exact holdInputs_inv P hw ids _ (by split <;> first | exact h | exact hw _ _ h)

/-- The hold of the inputs keeps every task's id, state and place, and every field a return reads but the tasks. -/
theorem holdInputs_frame (st : Stepping) (ids : List String) :
    (holdInputs st ids).s.tasks.map idStatePlace = st.s.tasks.map idStatePlace ∧
      (holdInputs st ids).s.applied = st.s.applied ∧ (holdInputs st ids).s.movedAt = st.s.movedAt ∧
      (holdInputs st ids).effects = st.effects :=
  holdInputs_inv (fun q => q.s.tasks.map idStatePlace = st.s.tasks.map idStatePlace ∧ q.s.applied = st.s.applied ∧
      q.s.movedAt = st.s.movedAt ∧ q.effects = st.effects)
    (fun x ti ⟨h1, h2, h3, h4⟩ => by
      obtain ⟨e1, e2, e3, e4⟩ := waitVerifying_frame x ti
      exact ⟨e1.trans h1, e2.trans h2, e3.trans h3, e4.trans h4⟩)
    ids st ⟨rfl, rfl, rfl, rfl⟩


private theorem returnedInput_keeps (s : State) (id : String) :
    (returnedInput s id).id = (s.tasks.getD (taskIndex s.tasks id).1 default).id ∧
      (returnedInput s id).«at» = lastImplementation (s.tasks.getD (taskIndex s.tasks id).1 default) ∧
      (returnedInput s id).line = (s.tasks.getD (taskIndex s.tasks id).1 default).line :=
  ⟨rfl, rfl, rfl⟩

/-- The return's proofs reason about `returnInputStep`, not `returnAttested`'s unfolded loop body:
unifying `returnStep_shape` with that body unfolds `oweFailedFrom` and `enter`, about a minute a use. -/
private theorem returnInputStep_returnStep {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id))
    (t : Task) (row : Row) (carried : Handoff)
    (hmove : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = false) :
    ReturnStep q (returnInputStep q t row carried id) (taskIndex q.s.tasks id).1 id := by
  obtain ⟨hid, hat, hl⟩ := returnedInput_keeps q.s id
  rw [returnInputStep_moved q t row carried id hmove]
  obtain ⟨ow, L, m, hL, -⟩ := leftFrom_eq q (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)
    (lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
  simp only [hL]
  refine ReturnStep.of_left (ow := ow) (L := L) (m := m) ?_
  exact returnStep_shape (q := { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m })
    hfound (returnedInput q.s id) carried (returnWhy q.s t row id) hid hat hl

private theorem forIn_yield_invariant {α β : Type} (l : List α) (init : β) (g : α → β → β) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (g a b)) :
    P (Id.run (forIn l init fun a b => pure (ForInStep.yield (g a b)))) :=
  forIn_invariant_mem l init _ P h0 hs

/-- A task that implements nothing has no implementing place: `lastImplementation` answers 0. -/
theorem lastImplementation_of_implements {t : Task} (h : implements t = false) : lastImplementation t = 0 := by
  have hall : ∀ s ∈ t.line.reverse, s.implements = false := by
    intro s hs
    unfold implements at h
    simpa using List.any_eq_false.mp h s (List.mem_reverse.mp hs)
  unfold lastImplementation
  simp only [Id.run_bind]
  generalize t.line.reverse = l at hall ⊢
  generalize Int64.ofNat t.line.length = p
  induction l generalizing p with
  | nil => rfl
  | cons s rest ih =>
    rw [List.forIn_cons]
    simp only [hall s List.mem_cons_self, Bool.false_eq_true, ↓reduceIte]
    exact ih (fun x hx => hall x (List.mem_cons_of_mem _ hx)) (p - 1)

/-- `waitAttestation` keeps the line of the task it holds. -/
theorem waitAttestation_line (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    ((waitAttestation st ti).s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · simp only [putTask, getD_set_self hi]
  · rfl

/-- The hold keeps the task at `j` if every listed input found at `j` has no implementing place. -/
private theorem holdInputs_getD (ids : List String) (st : Stepping) (j : Nat)
    (hskip : ∀ id ∈ ids, (taskIndex st.s.tasks id).1 = j →
      lastImplementation (st.s.tasks.getD j default) = 0) :
    (holdInputs st ids).s.tasks.getD j default = st.s.tasks.getD j default := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih =>
    unfold holdInputs
    dsimp only
    split
    · exact ih st (fun a ha => hskip a (List.mem_cons_of_mem _ ha))
    · rename_i hguard
      rcases waitVerifying_getD st (taskIndex st.s.tasks id).1 j with hkeep | ⟨hidx, -, -, -⟩
      · refine (ih (waitVerifying st (taskIndex st.s.tasks id).1) ?_).trans hkeep
        intro a ha haidx
        rw [taskIndex_of_ids a (waitVerifying_tasks st (taskIndex st.s.tasks id).1).2.1] at haidx
        rw [hkeep]
        exact hskip a (List.mem_cons_of_mem _ ha) haidx
      · exfalso
        apply hguard
        rw [← hidx, hskip id List.mem_cons_self hidx.symm]
        simp

theorem returnAttested_returns (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    :
    let p := returnAttested st ti c
    p.1 = true ∧ p.2.s.applied = st.s.applied ∧ p.2.s.movedAt = st.s.movedAt ∧
    p.2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (p.2.s.tasks.getD ti default).wait = WaitAttestation ∧
    (p.2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
        (st.s.tasks.getD j default).id ≠ id) →
      p.2.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, p.2.effects = st.effects ++ m := by
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨-, -, -, wids, -, -, -⟩ := waitAttestation_shape st ti hi
  have hwline := waitAttestation_line st ti hi
  have htells : (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks =
      (waitAttestation st ti).s.tasks :=
    (returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).1
  have key : ∀ q, ReturnShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q ∧
      q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default →
      q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧
      q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (q.s.tasks.getD ti default).wait = WaitAttestation ∧
      (q.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
      (∀ j, j ≠ ti → (∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default)
        (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
        (st.s.tasks.getD j default).id ≠ id) → q.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      ∃ m, q.effects = st.effects ++ m :=
    fun _ h => returns_of_shape hi h.2 h.1
  have hfst : (returnAttested st ti c).1 = true := by
    obtain ⟨hg, hfe⟩ := returnAttested_guards ha himp hin hf
    unfold returnAttested returnAttestedAt
    simp only [Id.run_pure, Id.run_bind, hg, hfe, Bool.false_eq_true, ↓reduceIte]
  refine ⟨hfst, ?_⟩
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti c ha himp hin hf hv]
    let first := failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)
    have hstart : ReturnShape st (waitAttestation st ti).s.tasks (failedFor st ti) first :=
      returnTells_shape st ti _ _ _ hi
    obtain ⟨hap, hmoved, hids, hother, heffects⟩ := hstart
    obtain ⟨hframe, hap', hmoved', heffects'⟩ := holdInputs_frame first (failedFor st ti)
    have hids' : (holdInputs first (failedFor st ti)).s.tasks.map (·.id) = first.s.tasks.map (·.id) := by
      simpa only [List.map_map, Function.comp_def, idStatePlace] using
        congrArg (List.map (fun p : String × TaskState × Int64 => p.1)) hframe
    have hfound' : ∀ id ∈ failedFor st ti, id ∈ first.s.tasks.map (·.id) := by
      rw [hids, wids]
      exact hfound
    refine key _ ⟨⟨hap'.trans hap, hmoved'.trans hmoved, hids'.trans hids, ?_, ?_⟩, ?_⟩
    · intro j hj
      refine (holdInputs_getD (failedFor st ti) first j ?_).trans (hother j hj)
      intro id hid hidx
      exfalso
      apply hj id hid
      rw [← hidx, ← getD_id_of_ids hids]
      exact (taskIndex_found (hfound' id hid)).2.2
    · rw [heffects']
      exact heffects
    · have htask : first.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default :=
        congrArg (·.getD ti default) htells
      refine (holdInputs_getD (failedFor st ti) first ti ?_).trans htask
      intro _ _ _
      rw [htask, lastImplementation_line hwline, lastImplementation_of_implements himp]
  have hv := Bool.of_not_eq_true hv
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_invariant _ _ _
    (fun q => ReturnShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q ∧
      q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    ⟨returnTells_shape st ti _ _ _ hi, congrArg (·.getD ti default) htells⟩ ?_)
  intro id hid q hq
  have hfW : id ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.1.2.2.1 ▸ hfW
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact hq
  · have hne : (taskIndex q.s.tasks id).1 ≠ ti := by
      intro heq
      apply hc
      rw [heq, hq.2, lastImplementation_line hwline, lastImplementation_of_implements himp]
      simp
    exact returnShape_keep hq hid hfW hne (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))

/-! ## Where each failed input goes -/

/-- `forIn_invariant_mem` for a loop whose every pass goes on, where the invariant may read the
elements already passed. -/
theorem forIn_yield_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, a ∈ l → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices ∀ (l' done : List α) (b : β), (∀ a ∈ l', a ∈ l) → P done b → P (done ++ l') (forIn l' b f) by
    simpa using this l [] init (fun _ h => h) h0
  intro l'
  induction l' with
  | nil => intro done b _ h; simp only [List.append_nil]; exact h
  | cons a l' ih =>
    intro done b hl h
    obtain ⟨b', hf, hP⟩ := hs done a b (hl a List.mem_cons_self) h
    rw [List.forIn_cons, hf]
    have := ih (done ++ [a]) b' (fun x hx => hl x (List.mem_cons_of_mem _ hx)) hP
    rw [List.append_assoc, List.singleton_append] at this
    exact this

/-- `ReturnShape`, and where the task of the failed input `id0` stands: as it started, `T0`, until
the loop passes `id0`, and from then on at `T0`'s last implementing place on `T0`'s line. -/
def PlaceShape (st : Stepping) (ts : List Task) (L : List String) (id0 : String) (T0 : Task)
    (done : List String) (q : Stepping) : Prop :=
  ReturnShape st ts L q ∧
    (id0 ∈ done → (q.s.tasks.getD (taskIndex ts id0).1 default).«at» = lastImplementation T0 ∧
      (q.s.tasks.getD (taskIndex ts id0).1 default).line = T0.line) ∧
    (id0 ∉ done → q.s.tasks.getD (taskIndex ts id0).1 default = T0)

theorem placeShape_skip {st q : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hT0 : revocable T0 = true) (hT0' : lastImplementation T0 ≠ 0)
    (hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) == 0) = true) :
    PlaceShape st ts L id0 T0 (done ++ [a]) q := by
  obtain ⟨hRS, hin, hout⟩ := hq
  refine ⟨hRS, fun hm => ?_, fun hn => hout fun h => hn (List.mem_append_left _ h)⟩
  rcases List.mem_append.mp hm with h | h
  · exact hin h
  · simp only [List.mem_singleton] at h
    subst h
    by_cases hd : id0 ∈ done
    · exact hin hd
    · rw [taskIndex_of_ids id0 hRS.2.2.1, hout hd, hT0] at hc
      simp [hT0'] at hc

theorem placeShape_step {st q r : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hL : a ∈ L) (hf : a ∈ ts.map (·.id)) (hf0 : id0 ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks a).1 a) : PlaceShape st ts L id0 T0 (done ++ [a]) r := by
  obtain ⟨hRS, hin, hout⟩ := hq
  have qids := hRS.2.2.1
  have hRS' := returnShape_step hRS hL hf hr
  obtain ⟨-, -, -, w, rt, -, wat, wl⟩ := hr
  have hidx : taskIndex q.s.tasks a = taskIndex ts a := taskIndex_of_ids a qids
  obtain ⟨-, hka, hkaid⟩ := taskIndex_found hf
  obtain ⟨-, -, hk0id⟩ := taskIndex_found hf0
  refine ⟨hRS', ?_, ?_⟩
  · intro hm
    by_cases ha0 : a = id0
    · subst ha0
      have hlen : (taskIndex ts a).1 < q.s.tasks.length := by
        rw [← List.length_map (f := (·.id)), qids, List.length_map]
        exact hka
      have hline : (q.s.tasks.getD (taskIndex ts a).1 default).line = T0.line := by
        by_cases hd : a ∈ done
        · exact (hin hd).2
        · rw [hout hd]
      rw [hidx] at rt wat wl
      rw [rt, getD_set_self hlen]
      exact ⟨wat.trans (lastImplementation_line hline), wl.trans hline⟩
    · have hne : (taskIndex q.s.tasks a).1 ≠ (taskIndex ts id0).1 := by
        rw [hidx]
        intro h
        apply ha0
        rw [← hkaid, h, hk0id]
      rw [rt, getD_set_ne hne]
      apply hin
      rcases List.mem_append.mp hm with h | h
      · exact h
      · simp only [List.mem_singleton] at h
        exact absurd h.symm ha0
  · intro hn
    have ha0 : a ≠ id0 := fun h => hn (List.mem_append_right _ (List.mem_singleton.mpr h.symm))
    have hne : (taskIndex q.s.tasks a).1 ≠ (taskIndex ts id0).1 := by
      rw [hidx]
      intro h
      apply ha0
      rw [← hkaid, h, hk0id]
    rw [rt, getD_set_ne hne]
    exact hout fun h => hn (List.mem_append_left _ h)

/-- Each failed input that is revocable and has an implementing step goes back to its last implementing place,
wherever some input failed. -/
theorem returnAttested_places (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    (hv : aTaskVerifies st.s.tasks = false)
    :
    ∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
      revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ((returnAttested st ti c).2.s.tasks.getD (taskIndex st.s.tasks id).1 default).«at» =
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) := by
  intro id0 hid0 hgoes hlast
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨-, -, -, wids, -, -, wj⟩ := waitAttestation_shape st ti hi
  have hf0W : id0 ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id0 hid0
  have hidx0 : taskIndex (waitAttestation st ti).s.tasks id0 = taskIndex st.s.tasks id0 := taskIndex_of_ids id0 wids
  have hkti : (taskIndex st.s.tasks id0).1 ≠ ti := by
    intro h
    apply hlast
    rw [h, lastImplementation_of_implements himp]
  have key : ∀ q, PlaceShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry)
      id0 (st.s.tasks.getD (taskIndex st.s.tasks id0).1 default)
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q →
      (q.s.tasks.getD (taskIndex st.s.tasks id0).1 default).«at» =
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id0).1 default) := by
    intro q hq
    have := (hq.2.1 hid0).1
    rwa [hidx0] at this
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_mem _ _ _ _ ⟨returnTells_shape st ti _ _ _ hi, fun h => absurd h List.not_mem_nil,
    fun _ => ?_⟩ ?_)
  · rw [hidx0]
    exact (congrArg (fun l => l.getD (taskIndex st.s.tasks id0).1 default)
      (returnAttested_tells (waitAttestation st ti) _ _).1).trans (wj _ hkti)
  intro done id q hid hq
  have hfW : id ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.1.2.2.1 ▸ hfW
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact ⟨q, rfl, placeShape_skip hq hgoes hlast hc⟩
  · exact ⟨_, rfl, placeShape_step hq hid hfW hf0W
      (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))⟩

/-! ## Effects emitted by a return -/

def failedTellSegments (st : Stepping) (t : Task) : List String → List (String × List Effect)
  | [] => []
  | id :: ids =>
    let next := tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    (id, next.effects.drop st.effects.length) :: failedTellSegments next t ids

theorem failedTellSegments_inputs (st : Stepping) (t : Task) (ids : List String) :
    (failedTellSegments st t ids).map Prod.fst = ids := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [failedTellSegments, ih]

theorem failedTells_cons (st : Stepping) (t : Task) (id : String) (ids : List String) :
    failedTells st t (id :: ids) =
      failedTells (tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf st.s.evidence id t.id t.«at»).1.readHead) t ids := by
  simp [failedTells, List.forIn_cons]

theorem failedTellSegments_effects (st : Stepping) (t : Task) (ids : List String) :
    (failedTells st t ids).effects =
      st.effects ++ (failedTellSegments st t ids).flatMap Prod.snd := by
  induction ids generalizing st with
  | nil => simp [failedTells, failedTellSegments]
  | cons id ids ih =>
    let next := tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    obtain ⟨_, _, _, _, _, _, m, hm, _⟩ :=
      tellInputHead_shape st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    have hn : next.effects = st.effects ++ m := hm
    have hd : next.effects.drop st.effects.length = m := by simp [hn]
    rw [failedTells_cons]
    change (failedTells next t ids).effects = _
    rw [ih next]
    simp only [failedTellSegments, List.flatMap_cons, List.flatMap_nil]
    change next.effects ++ _ = st.effects ++ (next.effects.drop st.effects.length ++ _)
    rw [hd, hn, List.append_assoc]

/-- What `waitAttestation` keeps of the state, and the effects it adds: the moots of the starts it withdraws. -/
theorem waitAttestation_fields (st : Stepping) (ti : Nat) :
    (waitAttestation st ti).s.issue = st.s.issue ∧ (waitAttestation st ti).s.evidence = st.s.evidence ∧
    ∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧ ∀ f ∈ moots, f.kind = EffectMoot := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · exact ⟨rfl, rfl, _, rfl, fun f hf => (mem_emitted_moot hf).1⟩
  · exact ⟨rfl, rfl, [], by simp, by simp⟩

/-- The effects a failed attestation's return adds, in order: the moots of the attester's starts its wait withdraws,
the tells of the failed heads of the inputs not on main (`toldFor`), then the rest: no tell names an input whose work
is on main (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem input_tells_prefix (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    ∃ moots inputTells rest,
      (returnAttested st ti c).2.effects = st.effects ++ moots ++ inputTells ++ rest ∧
      (∀ f ∈ moots, f.kind = EffectMoot) ∧
      inputTells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
        (toldFor st ti)).flatMap Prod.snd ∧
      ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by
  obtain ⟨hiw, hew, moots, heff, hmoots⟩ := waitAttestation_fields st ti
  obtain ⟨_, _, _, _, _, _, tells, htells, htells_kind⟩ :=
    returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)
  have hseg : tells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).flatMap Prod.snd := by
    exact List.append_cancel_left (htells.symm.trans (failedTellSegments_effects _ _ _))
  have hfirst : ∀ f ∈ tells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by
    intro f hm
    simpa only [hiw, hew] using htells_kind f hm
  by_cases hv : aTaskVerifies st.s.tasks = true
  · refine ⟨moots, tells, [], ?_, hmoots, hseg, hfirst⟩
    rw [returnAttested_held_trace st ti c ha himp hin hf hv, (holdInputs_frame _ _).2.2.2, List.append_nil]
    rw [failedTells, htells, heff]
  have hv := Bool.of_not_eq_true hv
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨_, _, _, wids, _, _, _⟩ := waitAttestation_shape st ti hi
  have htids := (returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).1
  have hstartids : (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [failedTells, htids, wids]
  have key : ∀ q, ReturnShape (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
        (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks (failedFor st ti) q →
      ∃ moots' inputTells rest, q.effects = st.effects ++ moots' ++ inputTells ++ rest ∧
        (∀ f ∈ moots', f.kind = EffectMoot) ∧
        inputTells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
          (toldFor st ti)).flatMap Prod.snd ∧
        ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
          f.tell.why = inputHeadWords id st.s.issue "failed"
            (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
            (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
            f.tell.task := by
    intro q hq
    obtain ⟨rest, hr⟩ := hq.2.2.2.2
    refine ⟨moots, tells, rest, ?_, hmoots, hseg, hfirst⟩
    rw [hr]
    change (failedTells _ _ _).effects ++ rest = _
    rw [failedTells, htells, heff]
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_invariant _ _ _ _ ⟨rfl, rfl, rfl, fun _ _ => rfl, [], (List.append_nil _).symm⟩ ?_)
  intro id hid q hq
  have hfstart : id ∈ (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).s.tasks.map (·.id) := hstartids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.2.2.1 ▸ hfstart
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact hq
  · exact returnShape_step hq hid hfstart (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))

theorem oweFailedFrom_shape (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    oweFailedFrom effects from_ id place why = effects ∨
      ∃ i, from_ ≤ i ∧ oweFailedFrom effects from_ id place why =
        effects.set i { effects.getD i default with owe.failed := why } := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  have key : ∀ p : Option Nat × Nat, (p.1 = none ∨ ∃ i, p.1 = some i ∧ from_ ≤ i) →
      ((Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
              e.owe.place == place) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = none ∨
        ∃ i, (Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
              e.owe.place == place) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = some i ∧ from_ ≤ i) := by
    intro p hp
    refine forIn_invariant effects p _ (fun q => q.1 = none ∨ ∃ i, q.1 = some i ∧ from_ ≤ i) hp ?_
    intro e q hq
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact Or.inr ⟨q.2, rfl, hc.1.1.1⟩
    · exact hq
  have hk := key (none, 0) (Or.inl rfl)
  split
  · exact Or.inl rfl
  · rename_i at_ heq
    rcases hk with h | ⟨i, hi, hge⟩
    · rw [heq] at h
      cases h
    · rw [heq] at hi
      cases hi
      exact Or.inr ⟨at_, hge, rfl⟩

theorem oweFailedFrom_account (effects : List Effect) (from_ : Nat) (id : String) {place : Int64}
    (why : FailedInput) :
    oweFailedFrom effects from_ id place why = effects ∨
      ∃ i, from_ ≤ i ∧
        (∀ j, j ≠ i →
          (oweFailedFrom effects from_ id place why).getD j default = effects.getD j default) ∧
        (i < effects.length →
          (oweFailedFrom effects from_ id place why).getD i default =
            { effects.getD i default with owe.failed := why }) := by
  rcases oweFailedFrom_shape effects from_ id (place := place) why with h | ⟨i, hi, h⟩
  · exact Or.inl h
  · refine Or.inr ⟨i, hi, ?_, ?_⟩
    · intro j hj
      rw [h]
      exact getD_set_ne (Ne.symm hj)
    · intro hlt
      rw [h, getD_set_self hlt]

def returnedOwe (id : String) : Effect :=
  { (default : Effect) with kind := EffectOweTask, owe := { (default : Owe) with task := id } }

/-- The effect at `i`, at or after `from_`, owes `id`'s start at `place`: an `owe_task`, or an `await_agent` that
keeps it until its agent is free. -/
def OweAt (effects : List Effect) (from_ : Nat) (id : String) (place : Int64) (i : Nat) : Prop :=
  from_ ≤ i ∧ ∃ e, effects[i]? = some e ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id ∧
    e.owe.place = place

/-- Only the last start of `id` at `place` owed at or after `from_` receives the failure; if there is none, the
effects are unchanged (Go's 977ea3c3: where `place` is a member of a group of joined steps, the entry starts each
member, and the failure goes on the start at `place`). -/
def FailureMark (before after : List Effect) (from_ : Nat) (id : String) (place : Int64) (why : FailedInput) :
    Prop :=
  ((∀ i, ¬ OweAt before from_ id place i) → after = before) ∧
  (∀ i e, from_ ≤ i → before[i]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    e.owe.task = id → e.owe.place = place →
    (∀ j, i < j → ¬ OweAt before from_ id place j) →
    after = before.set i { e with owe.failed := why })

def LastReturnedOwe (f : List Effect → Nat → String → Int64 → FailedInput → List Effect) : Prop :=
  ∀ effects from_ id place why, FailureMark effects (f effects from_ id place why) from_ id place why

theorem OweAt.lt {effects : List Effect} {from_ : Nat} {id : String} {place : Int64} {i : Nat}
    (h : OweAt effects from_ id place i) : i < effects.length := by
  obtain ⟨_, e, he, _⟩ := h
  exact (List.getElem?_eq_some_iff.mp he).1

theorem oweAt_append_lt {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {place : Int64} {i : Nat}
    (hi : i < done.length) : OweAt (done ++ [e]) from_ id place i ↔ OweAt done from_ id place i := by
  unfold OweAt
  rw [List.getElem?_append_left hi]

theorem oweAt_append_self {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {place : Int64} :
    OweAt (done ++ [e]) from_ id place done.length ↔
      from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id ∧
        e.owe.place = place := by
  constructor
  · rintro ⟨hf, e', he, hk, ht, hp⟩
    rw [List.getElem?_concat_length, Option.some.injEq] at he
    subst he
    exact ⟨hf, hk, ht, hp⟩
  · rintro ⟨hf, hk, ht, hp⟩
    exact ⟨hf, e, List.getElem?_concat_length, hk, ht, hp⟩

theorem oweAt_append_cases {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {place : Int64} {i : Nat}
    (h : OweAt (done ++ [e]) from_ id place i) :
    (i < done.length ∧ OweAt done from_ id place i) ∨
      (i = done.length ∧ from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧
        e.owe.task = id ∧ e.owe.place = place) := by
  have hlt := h.lt
  simp only [List.length_append, List.length_singleton] at hlt
  by_cases hi : i < done.length
  · exact Or.inl ⟨hi, (oweAt_append_lt hi).mp h⟩
  · have he : i = done.length := by omega
    subst he
    exact Or.inr ⟨rfl, oweAt_append_self.mp h⟩

/-- What the loop of `oweFailedFrom` holds after the effects `done`: its index counts them, and what it
found is the last start of `id` at `place` owed at or after `from_` among them, if there is one. -/
def OweSearch (done : List Effect) (from_ : Nat) (id : String) (place : Int64) (q : Option Nat × Nat) : Prop :=
  q.2 = done.length ∧ (q.1 = none → ∀ i, ¬ OweAt done from_ id place i) ∧
    ∀ a, q.1 = some a → OweAt done from_ id place a ∧ ∀ j, a < j → ¬ OweAt done from_ id place j

theorem oweSearch_hit {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {place : Int64}
    {q : Option Nat × Nat} (hq : OweSearch done from_ id place q)
    (hc : (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
      e.owe.place == place) = true) :
    OweSearch (done ++ [e]) from_ id place (some q.2, q.2 + 1) := by
  obtain ⟨hlen, -, -⟩ := hq
  simp only [Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq] at hc
  obtain ⟨⟨⟨hge, hk⟩, ht⟩, hp⟩ := hc
  refine ⟨by simp [hlen], fun h => absurd h (by simp), fun a ha => ?_⟩
  have ha' : q.2 = a := by simpa using ha
  subst ha'
  refine ⟨?_, fun j hj hoj => ?_⟩
  · rw [hlen]
    exact oweAt_append_self.mpr ⟨by omega, hk, ht, hp⟩
  · have hlt := hoj.lt
    simp only [List.length_append, List.length_singleton] at hlt
    omega

theorem oweSearch_miss {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {place : Int64}
    {q : Option Nat × Nat} (hq : OweSearch done from_ id place q)
    (hc : ¬ (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
      e.owe.place == place) = true) :
    OweSearch (done ++ [e]) from_ id place (q.1, q.2 + 1) := by
  obtain ⟨hlen, hnone, hsome⟩ := hq
  have hnew : ¬ OweAt (done ++ [e]) from_ id place done.length := by
    intro h
    obtain ⟨hf, hk, ht, hp⟩ := oweAt_append_self.mp h
    apply hc
    simp only [Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq]
    exact ⟨⟨⟨by omega, hk⟩, ht⟩, hp⟩
  refine ⟨by simp [hlen], fun h i hi => ?_, fun a ha => ?_⟩
  · rcases oweAt_append_cases hi with ⟨_, hi'⟩ | ⟨rfl, -⟩
    · exact hnone h i hi'
    · exact hnew hi
  · obtain ⟨hoa, hafter⟩ := hsome a ha
    refine ⟨(oweAt_append_lt hoa.lt).mpr hoa, fun j hj hoj => ?_⟩
    rcases oweAt_append_cases hoj with ⟨_, hj'⟩ | ⟨rfl, -⟩
    · exact hafter j hj hj'
    · exact hnew hoj

theorem oweFailedFrom_search (effects : List Effect) (from_ : Nat) (id : String) (place : Int64) :
    OweSearch effects from_ id place (Id.run (forIn effects ((none : Option Nat), 0) fun e __s =>
      if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
          e.owe.place == place) = true then
        pure (ForInStep.yield (some __s.2, __s.2 + 1))
      else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat) := by
  refine forIn_yield_induct effects _ _ (fun done q => OweSearch done from_ id place q)
    ⟨rfl, fun _ i h => absurd h.lt (by simp), fun a h => absurd h (by simp)⟩ ?_
  intro done e q hq
  split
  · rename_i hc
    exact ⟨_, rfl, oweSearch_hit hq hc⟩
  · rename_i hc
    exact ⟨_, rfl, oweSearch_miss hq hc⟩

theorem oweFailedFrom_none (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput)
    (hno : ∀ i, ¬ OweAt effects from_ id place i) : oweFailedFrom effects from_ id place why = effects := by
  obtain ⟨-, -, hsome⟩ := oweFailedFrom_search effects from_ id place
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rfl
  · rename_i a heq
    exact absurd (hsome a heq).1 (hno a)

theorem oweFailedFrom_last (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput)
    {i : Nat} (hi : OweAt effects from_ id place i) (hlast : ∀ j, i < j → ¬ OweAt effects from_ id place j) :
    oweFailedFrom effects from_ id place why = effects.set i { effects.getD i default with owe.failed := why } := by
  obtain ⟨-, hnone, hsome⟩ := oweFailedFrom_search effects from_ id place
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rename_i heq
    exact absurd hi (hnone heq i)
  · rename_i a heq
    obtain ⟨ha, hafter⟩ := hsome a heq
    have hai : a = i := by
      rcases Nat.lt_trichotomy a i with hlt | heq' | hgt
      · exact absurd hi (hafter i hlt)
      · exact heq'
      · exact absurd ha (hlast a hgt)
    subst hai
    rfl

theorem oweFailedFrom_last_returned_owe : LastReturnedOwe oweFailedFrom := by
  intro effects from_ id place why
  refine ⟨oweFailedFrom_none effects from_ id why, fun i e hf he hk ht hp hlast => ?_⟩
  rw [oweFailedFrom_last effects from_ id why ⟨hf, e, he, hk, ht, hp⟩ hlast]
  have hd : effects.getD i default = e := by
    simp [List.getD_eq_getElem?_getD, he]
  rw [hd]

theorem emits_effects (l : List Effect) (X : Stepping) :
    ∃ tells, (Id.run (forIn l X fun e q => pure (ForInStep.yield (emit q e).2)) : Stepping).effects =
      X.effects ++ tells ∧ tells.map Effect.kind = l.map Effect.kind := by
  refine forIn_yield_induct l X _ (fun done q => ∃ tells, q.effects = X.effects ++ tells ∧
    tells.map Effect.kind = done.map Effect.kind) ⟨[], by simp, rfl⟩ ?_
  rintro done e q ⟨tells, h1, h2⟩
  refine ⟨(emit q e).2, rfl, tells ++ [{ e with id := q.s.lastEffect + 1 }], ?_, ?_⟩
  · simp [emit, h1]
  · simp [h2]

/-- The returned input's entry effects, with the failure details written from where they start, after the withdrawal
of the place it leaves (`leftFrom`, LEGION 2026-12-19 04:37:14Z): `q` is the stepping that withdrawal leaves. The
failure marking independently specifies the last matching owe, or leaves the effects unchanged. -/
theorem returnInputStep_effects (p : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (hmove : (!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = false) :
    let q := leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    ∃ entered marked,
      (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true carried "" default).effects = q.effects ++ entered ∧
      FailureMark (q.effects ++ entered) marked q.effects.length id
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) (returnWhy p.s t row id) ∧
      (returnInputStep p t row carried id).effects = marked := by
  intro q
  obtain ⟨-, -, entered, he⟩ := enter_append
    { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
    (returnedInput p.s id) true carried "" default
  let X : Stepping :=
    { (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true carried "" default) with
      effects := oweFailedFrom
        (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
          (returnedInput p.s id) true carried "" default).effects
        q.effects.length id (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
        (returnWhy p.s t row id) }
  obtain ⟨ws, hw⟩ := markAgentWait_eq X q.effects.length id
    (place := lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) (returnWhy p.s t row id)
  refine ⟨entered, oweFailedFrom (q.effects ++ entered) q.effects.length id
    (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) (returnWhy p.s t row id),
    he, oweFailedFrom_last_returned_owe _ _ _ _ _, ?_⟩
  rw [returnInputStep_moved p t row carried id hmove]
  show (markAgentWait X q.effects.length id (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    (returnWhy p.s t row id)).effects = _
  rw [hw]
  show oweFailedFrom _ _ _ _ _ = _
  rw [he]

theorem tellInputHead_no_waiters (st : Stepping) (input source verdict head : String)
    (h : tasksWaitingOn st.s.tasks input = []) :
    tellInputHead st input source verdict head = st := by
  simp [tellInputHead, h]

theorem tellInputHead_single_ineligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (bad : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = true) :
    tellInputHead st input source verdict head = st := by
  simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure, bad, ↓reduceIte]

theorem tellInputHead_single_no_run (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = false) :
    tellInputHead st input source verdict head = st := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, Bool.not_false, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, Bool.not_false, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

theorem tellInputHead_single_already_told (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (told : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = true) :
    tellInputHead st input source verdict head = st := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, told, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, told, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

theorem tellInputHead_single_eligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (fresh : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = false) :
    let t := (taskOf st.s.tasks id).1
    let place := if t.state == TaskPassed || t.wait == WaitAttestation then lastImplementation t else t.«at»
    let recipient := (inputHeadRecipient st.s.runs t place).1
    let told : Told := {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" }
    tellInputHead st input source verdict head =
      (emit { st with s.told := putTold st.s.told told }
        { (default : Effect) with
          kind := EffectTell
          tell := { claim := recipient.claim, role := recipient.role, task := id,
                    why := inputHeadWords input st.s.issue verdict head source id } }).2 := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, fresh, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, fresh, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

/-! ## Coverage: the hypotheses hold together, and the return moves an input -/

/-- An attesting plan: `b` attests the implementation of `a`, which passed at its second step, and
`b`'s attestation of `a` failed. -/
def returnExample : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
                  id := "a", «at» := 2, state := TaskPassed,
                  line := [{ (default : LineStep) with role := Implementer, implements := true },
                           { (default : LineStep) with role := "tester" }] },
                { (default : Task) with
                  id := "b", «at» := 1, state := TaskRunning, needs := ["a"],
                  line := [{ (default : LineStep) with role := "auditor", attests := true }] }],
      evidence := [{ (default : Attestation) with
                     task := "a", attester := "b", position := 1, verdict := VerdictFail }] },
    effects := [], «at» := 0 }

/-- Without this instance the hypotheses of `returnAttested_returns` and `returnAttested_places`
could contradict one another, and both would hold of every return. -/
theorem returnAttested_coverage :
    1 < returnExample.s.tasks.length ∧ returnExample.s.attests = true ∧
    implements (returnExample.s.tasks.getD 1 default) = false ∧
    (returnExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    attestedInputs returnExample.s (returnExample.s.tasks.getD 1 default)
      (returnExample.s.tasks.getD 1 default).«at» ≠ [] ∧
    failedInputs returnExample.s (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»
      (entryRun returnExample.s.runs (returnExample.s.tasks.getD 1 default).id
        (returnExample.s.tasks.getD 1 default).«at»
        (stepAt (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»).1.role).1.entry =
      ["a"] ∧
    revocable (returnExample.s.tasks.getD 0 default) = true ∧
    (returnExample.s.tasks.getD 1 default).id ≠ "a" ∧
    (taskIndex returnExample.s.tasks "a").1 = 0 ∧
    (returnExample.s.tasks.getD 0 default).state = TaskPassed ∧
    (returnExample.s.tasks.getD 0 default).«at» = 2 ∧
    lastImplementation (returnExample.s.tasks.getD 0 default) = 1 ∧
    ((returnAttested returnExample 1 default).2.s.tasks.getD 0 default).«at» = 1 := by
  decide

def tellSegmentsExample : Stepping :=
  { s := { (default : State) with
      tasks := [{ (default : Task) with
        id := "dependent", «at» := 1, state := TaskRunning, needs := ["a"]
        line := [{ (default : LineStep) with role := Implementer, implements := true }] }],
      runs := [{ (default : Run) with
        task := "dependent", place := 1, role := Implementer
        claim := "worker", entry := 1, given := true }] },
    effects := [], «at» := 0 }

theorem failedTellSegments_coverage :
    (failedTellSegments tellSegmentsExample default ["a", "unneeded"]).map
      (fun p => (p.1, p.2.length)) = [("a", 1), ("unneeded", 0)] := by
  decide +kernel

theorem returnInputTrace_coverage :
    let trace := (returnInputTrace returnExample (returnExample.s.tasks.getD 1 default)
      default default ["a", "b"]).1
    trace.map Prod.fst = ["a", "b"] ∧
    (trace.getD 0 default).2.1 = [] ∧
    (trace.getD 0 default).2.2 ≠ [] ∧
    (trace.getD 1 default).2.1 = (trace.getD 0 default).2.2 ∧
    (trace.getD 1 default).2.2 = (trace.getD 1 default).2.1 := by
  decide +kernel

def returnDuplicateExample : Stepping :=
  { returnExample with s := { returnExample.s with
      tasks := [{ returnExample.s.tasks.getD 0 default with id := "b" },
                { returnExample.s.tasks.getD 1 default with needs := ["b"] }],
      evidence := [{ (default : Attestation) with
                     task := "b", attester := "b", position := 1, verdict := VerdictFail }] } }

theorem returnAttested_duplicate_coverage :
    implements (returnDuplicateExample.s.tasks.getD 1 default) = false ∧
    (returnDuplicateExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    failedInputs returnDuplicateExample.s (returnDuplicateExample.s.tasks.getD 1 default) 1 0 = ["b", "b"] ∧
    (taskIndex returnDuplicateExample.s.tasks "b").1 = 0 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 0 default).«at» = 1 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 1 default).wait = WaitAttestation := by
  decide

/-- info: 'Workflow.lastImplementation_of_implements' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms lastImplementation_of_implements

/-- info: 'Workflow.waitAttestation_line' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_line

/-- info: 'Workflow.returnInput_returnInputStep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_returnInputStep

/-- info: 'Workflow.returnAttested_duplicate_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_duplicate_coverage

/-- info: 'Workflow.taskIndex_of_ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskIndex_of_ids

/-- info: 'Workflow.taskIndex_found' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskIndex_found

/-- info: 'Workflow.failedInputs_found' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failedInputs_found

/-- info: 'Workflow.enter_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_shape

/-- info: 'Workflow.enter_append' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_append

/-- info: 'Workflow.returnAttested_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_returns

/-- info: 'Workflow.returnAttested_places' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_places

/-- info: 'Workflow.returnAttested_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_coverage

/-- info: 'Workflow.input_tells_prefix' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms input_tells_prefix

/-- info: 'Workflow.oweFailedFrom_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_shape

/-- info: 'Workflow.returnInputStep_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputStep_effects

/-- info: 'Workflow.enter_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_attests

/-- info: 'Workflow.returnAttested_input_trace' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_input_trace
/-- info: 'Workflow.returnAttested_held_trace' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_held_trace
/-- info: 'Workflow.holdInputs_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdInputs_frame

/-- info: 'Workflow.returnInputTrace_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputTrace_chain

/-- info: 'Workflow.oweFailedFrom_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_none

/-- info: 'Workflow.oweFailedFrom_last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_last

/--
info: 'Workflow.oweFailedFrom_last_returned_owe' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oweFailedFrom_last_returned_owe


end Workflow
