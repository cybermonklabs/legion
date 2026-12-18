import Cores.Workflow.C5Frames
import Cores.Workflow.ProofsAttest

/-!
# The boot's adoption of the legacy waits, as a fold

`adoptLegacyAgentWaits` (`Step.lean`, LEGION's decision of 2026-12-18 03:49Z, into #10082) loops over the input's
tasks and holds the start of each that waits for its agent with no held start of its own (`legacyAgentWait`), as a
busy entry holds it (`holdForAgent`); where that task stands at a place its line does not hold, it clears the wait
instead, so the task stands unstarted (Main's decision of 2026-12-18). `adopt_foldl` writes the loop as a fold of one
pass, `adoptOne`, and `adoptOne_frame` states what one pass writes: the owed tasks (fewer, never more), the held starts,
the effect counter, and the wait of a task that waits for its agent at no step of its line (`TasksCleared`), with
effects appended; no row, run or other field. Every statement over every event of the copy's `step` (C5's
`step_good`, `step_keptBy`, `step_doneOut`, `step_keeps_inv`, `step_runs_sublist`) reads the event's case through
them; `LegacyWaits.lean` states the event's own rules.
-/

namespace Workflow

/-- One pass of `adoptLegacyAgentWaits`' loop over task `t`: the task of `t`'s id as the stepping holds it has its
start held for its agent (`holdForAgent`) where it waits for it with no held start of its own (`legacyAgentWait`) at a
step of its line, and its wait cleared where it waits at no step of its line. -/
def adoptOne (st : Stepping) (t : Task) : Stepping :=
  let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  if legacyAgentWait st.s u = true then
    if (stepAt u u.«at»).2 = true then
      holdForAgent st u (stepAt u u.«at»).1 { (default : Owe) with claim := claimOf st.s u u.«at» }
    else { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks u.id).1 { u with wait := "" } }
  else st

/-- The boot's loop is a fold of `adoptOne` over the input's tasks. -/
theorem adopt_foldl (s : State) (at_ : Core.Time) :
    adoptLegacyAgentWaits s at_ =
      ((s.tasks.foldl adoptOne { s, effects := [], «at» := at_ }).s,
        (s.tasks.foldl adoptOne { s, effects := [], «at» := at_ }).effects) := by
  unfold adoptLegacyAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  generalize ({ s, effects := [], «at» := at_ } : Stepping) = st0
  generalize s.tasks = l
  induction l generalizing st0 with
  | nil => rfl
  | cons t l ih =>
    rw [List.forIn_cons, List.foldl_cons]
    unfold adoptOne
    dsimp only
    split
    · split <;> simp only [pure_bind] <;> exact ih _
    · simp only [pure_bind]
      exact ih _

/-- A property every pass of the boot's loop keeps holds of what the loop leaves. -/
theorem adopt_inv (P : Stepping → Prop) (l : List Task) (st : Stepping) (h0 : P st)
    (h : ∀ x t, t ∈ l → P x → P (adoptOne x t)) : P (l.foldl adoptOne st) := by
  induction l generalizing st with
  | nil => exact h0
  | cons t l ih =>
    rw [List.foldl_cons]
    exact ih _ (h st t List.mem_cons_self h0) fun x u hu hx => h x u (List.mem_cons_of_mem _ hu) hx

/-- A task the boot holds a start of runs and waits for its agent, with no held start of its own: no waiter of its id
at its place with an episode, of the state's generation and not stale. -/
theorem legacyAgentWait_iff (s : State) (u : Task) :
    legacyAgentWait s u = true ↔ u.state = TaskRunning ∧ u.wait = WaitAgent ∧
      ¬ ∃ w ∈ s.agentWaiters, w.task = u.id ∧ w.place = u.«at» ∧ w.episode ≠ 0 ∧ w.generation = s.generation ∧
        invalidAgentWait s w = "" := by
  unfold legacyAgentWait
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true', List.any_eq_false, bne_iff_ne, ne_eq, not_exists,
    not_and, and_assoc]

/-- The task the boot holds a start of, read at the index `taskIndex` finds, is found again at that index by its own
id. -/
theorem taskIndex_getD_index (l : List Task) (id : String) (hne : l ≠ []) :
    (taskIndex l (l.getD (taskIndex l id).1 default).id).1 = (taskIndex l id).1 := by
  cases hf : (taskIndex l id).2
  · obtain ⟨x, xs, rfl⟩ := List.exists_cons_of_ne_nil hne
    have h0 : (taskIndex (x :: xs) id).1 = 0 := by
      rw [C5Frames.taskIndex_eq] at hf ⊢
      cases h : (x :: xs).findIdx? (fun t => t.id == id) with
      | none => rfl
      | some j => rw [h] at hf; simp at hf
    rw [h0]
    rw [C5Frames.taskIndex_eq, List.findIdx?_cons]
    simp
  · obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
    rw [hid]

/-- The index `taskIndex` gives in a list that holds a task is one of its places. -/
theorem taskIndex_lt (l : List Task) (id : String) (hne : l ≠ []) : (taskIndex l id).1 < l.length := by
  cases hf : (taskIndex l id).2
  · rw [C5Frames.taskIndex_eq] at hf ⊢
    cases h : l.findIdx? (fun t => t.id == id) with
    | none => exact List.length_pos_iff.mpr hne
    | some j => rw [h] at hf; simp at hf
  · exact (C5Frames.taskIndex_found hf).1

/-! ## The tasks a pass writes -/

/-- `b` is `a`, or `a` waits for its agent at no step of its line and `b` is `a` with its wait cleared. -/
def Clears (a b : Task) : Prop :=
  b = a ∨ a.state = TaskRunning ∧ a.wait = WaitAgent ∧ (stepAt a a.«at»).2 = false ∧ b = { a with wait := "" }

theorem Clears.refl (a : Task) : Clears a a := Or.inl rfl

theorem Clears.trans {a b c : Task} (h1 : Clears a b) (h2 : Clears b c) : Clears a c := by
  rcases h1 with rfl | ⟨h1, h2', h3, rfl⟩
  · exact h2
  · rcases h2 with rfl | ⟨-, hw, -, -⟩
    · exact Or.inr ⟨h1, h2', h3, rfl⟩
    · have hw' : ("" : String) = WaitAgent := hw
      exact absurd hw' (by decide)

theorem Clears.id {a b : Task} (h : Clears a b) : b.id = a.id := by
  rcases h with rfl | ⟨-, -, -, rfl⟩ <;> rfl

theorem Clears.same {a b : Task} (h : Clears a b) :
    b.id = a.id ∧ b.line = a.line ∧ b.«at» = a.«at» ∧ b.state = a.state ∧ b.ownersRetro = a.ownersRetro ∧
      b.agentHeldByChildren = a.agentHeldByChildren := by
  rcases h with rfl | ⟨-, -, -, rfl⟩ <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The tasks `ts` are `l`, place by place, but for waits cleared of tasks that wait for their agent at no step of
their line. -/
def TasksCleared (l ts : List Task) : Prop :=
  ts.length = l.length ∧ ∀ i, Clears (l.getD i default) (ts.getD i default)

theorem TasksCleared.refl (l : List Task) : TasksCleared l l := ⟨rfl, fun _ => Clears.refl _⟩

theorem TasksCleared.trans {a b c : List Task} (h1 : TasksCleared a b) (h2 : TasksCleared b c) : TasksCleared a c :=
  ⟨h2.1.trans h1.1, fun i => (h1.2 i).trans (h2.2 i)⟩

theorem TasksCleared.mem {l ts : List Task} (h : TasksCleared l ts) {b : Task} (hb : b ∈ ts) :
    ∃ a ∈ l, Clears a b := by
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hb
  have hil : i < l.length := h.1 ▸ hi
  have hc := h.2 i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hil,
    Option.getD_some] at hc
  exact ⟨l[i], List.getElem_mem hil, hc⟩

theorem TasksCleared.ids {l ts : List Task} (h : TasksCleared l ts) : ts.map (·.id) = l.map (·.id) := by
  apply List.ext_getElem (by simp [h.1])
  intro i h1 h2
  have hi : i < ts.length := by simpa using h1
  have hil : i < l.length := by simpa using h2
  have hc := h.2 i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hil,
    Option.getD_some] at hc
  simp only [List.getElem_map]
  exact hc.id

theorem TasksCleared.keep {l ts : List Task} (h : TasksCleared l ts) {a : Task} (ha : a ∈ l)
    (hn : ¬ (a.state = TaskRunning ∧ a.wait = WaitAgent ∧ (stepAt a a.«at»).2 = false)) : a ∈ ts := by
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp ha
  have hit : i < ts.length := h.1 ▸ hi
  have hc := h.2 i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hit,
    Option.getD_some] at hc
  rcases hc with hc | ⟨h1, h2, h3, -⟩
  · rw [← hc]; exact List.getElem_mem hit
  · exact absurd ⟨h1, h2, h3⟩ hn

/-! ## One pass -/

/-- `waitAgent` writes the task's wait, its held starts and the effect counter, and appends effects; nothing else. -/
theorem waitAgent_frame (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ ws L ms, waitAgent q t step start since =
      { s := { q.s with agentWaiters := ws,
                        tasks := putTask q.s.tasks (taskIndex q.s.tasks t.id).1 { t with wait := WaitAgent },
                        lastEffect := L },
        effects := q.effects ++ ms, «at» := q.«at» } := by
  unfold waitAgent
  simp only [Id.run_pure, mootAgentTask_spec, emit_eq, List.append_assoc]
  exact ⟨_, _, _, rfl⟩

/-- One pass of the boot's loop writes the owed tasks (withdrawing some, owing none), the held starts, the effect
counter and the waits of tasks that wait for their agent at no step of their line, and appends effects: no row, run or
other field. -/
theorem adoptOne_frame (st : Stepping) (t : Task) :
    ∃ ts ow ws L ms, adoptOne st t =
      { s := { st.s with tasks := ts, owed := ow, agentWaiters := ws, lastEffect := L }, effects := st.effects ++ ms,
        «at» := st.«at» } ∧ (∀ o ∈ ow, o ∈ st.s.owed) ∧ TasksCleared st.s.tasks ts := by
  unfold adoptOne
  dsimp only
  split
  · rename_i hl
    generalize hu : st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default = u at hl
    have hne : st.s.tasks ≠ [] := by
      intro h0
      rw [h0] at hu
      rw [← hu, List.getD_nil] at hl
      exact absurd ((legacyAgentWait_iff _ _).1 hl).1 (by decide)
    obtain ⟨hrun, hw, -⟩ := (legacyAgentWait_iff _ _).1 hl
    have hidx : (taskIndex st.s.tasks u.id).1 = (taskIndex st.s.tasks t.id).1 := by
      rw [← hu, taskIndex_getD_index _ _ hne]
    split
    · have hT : putTask st.s.tasks (taskIndex st.s.tasks u.id).1 { u with wait := WaitAgent } = st.s.tasks := by
        rw [← hw]
        show st.s.tasks.set (taskIndex st.s.tasks u.id).1 u = st.s.tasks
        rw [hidx, ← hu]
        exact C5Frames.set_getD_self _ _
      unfold holdForAgent
      obtain ⟨ws, L, ms, h⟩ := waitAgent_frame
        (mootOwed st (fun o => o.task == u.id && o.place == u.«at» && o.role == (stepAt u u.«at»).1.role)
          Core.EntrySuperseded) u (stepAt u u.«at»).1 { (default : Owe) with claim := claimOf st.s u u.«at» }
        (mootOwed st (fun o => o.task == u.id && o.place == u.«at» && o.role == (stepAt u u.«at»).1.role)
          Core.EntrySuperseded).«at»
      rw [h]
      simp only [mootOwed_eq] at hT ⊢
      rw [hT, List.append_assoc]
      exact ⟨_, _, ws, L, _, rfl, fun o ho => (List.mem_filter.mp ho).1, TasksCleared.refl _⟩
    · rename_i hs
      have hs' : (stepAt u u.«at»).2 = false := by simpa using hs
      refine ⟨putTask st.s.tasks (taskIndex st.s.tasks u.id).1 { u with wait := "" }, st.s.owed, st.s.agentWaiters,
        st.s.lastEffect, [], by simp, fun o ho => ho, ?_, ?_⟩
      · show (st.s.tasks.set _ _).length = _
        simp
      · intro i
        show Clears (st.s.tasks.getD i default) ((st.s.tasks.set (taskIndex st.s.tasks u.id).1 _).getD i default)
        rw [hidx]
        have hlt := taskIndex_lt st.s.tasks t.id hne
        by_cases hi : i = (taskIndex st.s.tasks t.id).1
        · subst hi
          rw [C5Frames.getD_set_self hlt, hu]
          exact Or.inr ⟨hrun, hw, hs', rfl⟩
        · simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hi)]
          exact Clears.refl _
  · exact ⟨st.s.tasks, st.s.owed, st.s.agentWaiters, st.s.lastEffect, [], by simp, fun o ho => ho,
      TasksCleared.refl _⟩

theorem adoptOne_cleared (x : Stepping) (y : Task) : TasksCleared x.s.tasks (adoptOne x y).s.tasks := by
  obtain ⟨ts, ow, ws, L, ms, h, -, htc⟩ := adoptOne_frame x y
  rw [h]
  exact htc

/-- A task that waits for its agent among the cleared tasks is one of the tasks they clear. -/
theorem TasksCleared.mem_waiting {l ts : List Task} (h : TasksCleared l ts) {b : Task} (hb : b ∈ ts)
    (hw : b.wait = WaitAgent) : b ∈ l := by
  obtain ⟨a, ha, hc⟩ := h.mem hb
  rcases hc with rfl | ⟨-, -, -, rfl⟩
  · exact ha
  · have hw' : ("" : String) = WaitAgent := hw
    exact absurd hw' (by decide)

/-- The boot's event writes the owed tasks (withdrawing some, owing none), the held starts, the effect counter and the
waits of tasks that wait for their agent at no step of their line: no row, run or other field of the state. -/
theorem adopt_frame (s : State) (at_ : Core.Time) :
    ∃ ts ow ws L, (adoptLegacyAgentWaits s at_).1 =
      { s with tasks := ts, owed := ow, agentWaiters := ws, lastEffect := L } ∧
      (∀ o ∈ ow, o ∈ s.owed) ∧ TasksCleared s.tasks ts := by
  rw [adopt_foldl]
  obtain ⟨ts, ow, ws, L, ms, h, hsub, htc⟩ := adopt_inv (fun x => ∃ ts ow ws L ms, x =
      { s := { s with tasks := ts, owed := ow, agentWaiters := ws, lastEffect := L }, effects := ms, «at» := at_ } ∧
        (∀ o ∈ ow, o ∈ s.owed) ∧ TasksCleared s.tasks ts) s.tasks _
    ⟨s.tasks, s.owed, s.agentWaiters, s.lastEffect, [], rfl, fun o ho => ho, TasksCleared.refl _⟩
    (fun x t _ ⟨ts, ow, ws, L, ms, hx, hsub, htc⟩ => by
      obtain ⟨ts', ow', ws', L', ms', h', hsub', htc'⟩ := adoptOne_frame x t
      subst hx
      exact ⟨ts', ow', ws', L', ms ++ ms', h', fun o ho => hsub o (hsub' o ho), htc.trans htc'⟩)
  exact ⟨ts, ow, ws, L, by rw [h], hsub, htc⟩

/-- info: 'Workflow.adopt_foldl' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_foldl
/-- info: 'Workflow.adopt_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_frame

end Workflow
