import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.C5Frames

/-!
# The start of a task that waits for its needs (LEGION's rule of 2026-12-17 23:11Z, item 2; the spec's R7)

"Legion starts a task when each task that it needs passed its last step. Where a task that it needs merges by itself,
a task that attests that task starts then too, and any other task starts when that merge is on main." The copy's
`startReady`, the settle's last pass, starts each task of the state the pass begins with (`P`) that may start
(`startsReady`: it stands before its first step, running, waiting for nothing, and each need is ready, `needReady`).
A start asks the task's join, as the engine starts a task with needs (LEGION's rule of 2026-12-18, agreed with the
coordinator: `workflow/line.go:531-545` and `:616`, `effects_starts.go:138`): a `start_task`, the moots of the starts
still owed to the task, the task put at place 1, running and waiting for its join, its attempt raised, and the join
(`startOne`). It owes no entry; the join's end starts the step, as for every join. It is a start, not a rejoin: no
rejoin reason and its Pass kept. A start of a task that ran before (a restart: Pass above 0) asks its join moved back
(LEGION's rule of 2026-12-18 on the restart). The runner may stop the task for a lost role, or hold its first step
awaiting children, when it applies the `start_task` (two engine writes, cited at `EffectStartTask`); the core's output
and these statements are the same either way.

- `needReady_merging`: a need that merges by itself and that the task does not attest is ready only where its work is
  on main (`onMain`).
- `startsReady_needs`: a task that may start has each of its needs, a task of the plan, ready.
- `start_asks_join`: a core start owes no entry; it asks the task's join (`AsksJoin`): the task stands at place 1,
  running, waiting for its join, its attempt raised and its Pass as it was; no start stays owed to it; and the start
  emits its `start_task`, the join (attempt raised, place 1, no reason, not carried, moved back exactly where the task
  ran before) and moots, and nothing else.
- `startReady_frame`: the start pass keeps the task ids and appends to the effects, and leaves each task that may not
  start as it was or made done (`DoneOrSame`): a task starts only where it may start.
- `startReady_starts`: where the issue is in the workflow and its tree does not linger, each task that may start is
  started: the pass emits its `start_task` and asks its join. No such task waits for ever.
- `startsReady_no_children_hold`: no children hold meets a start. A task that may start and does not need itself
  (`register_plan` refuses a cycle of waits) lives in a plan of two tasks or more, and `childrenHold` holds a plan of
  at most one (as the engine's `unboundChildrenHold`, `workflow/awaiting_children.go:415-417`, does).
-/

namespace Workflow

namespace StartRules

open SettleFrame

/-- A need that merges by itself and that `w` does not attest is ready only where its work is on main. -/
theorem needReady_merging {s : State} {w n : Task} (hm : merges n = true) (ha : attestsInput s w n.id = false)
    (h : needReady s w n = true) : onMain n = true := by
  unfold needReady at h
  simpa [hm, ha] using h

/-- A task that may start has each need, a task of the plan, ready. -/
theorem startsReady_needs {s : State} {t : Task} (h : startsReady s t = true) :
    ∀ id ∈ t.needs, (taskOf s.tasks id).2 = true ∧ needReady s t (taskOf s.tasks id).1 = true := by
  unfold startsReady at h
  simp only [Bool.and_eq_true, List.all_eq_true] at h
  exact h.2

/-- Two different members make a list of two or more. -/
theorem two_le_length_of_ne {l : List Task} {a b : Task} (ha : a ∈ l) (hb : b ∈ l) (hab : a ≠ b) :
    2 ≤ l.length := by
  match l, ha, hb with
  | [], ha, _ => simp at ha
  | [x], ha, hb =>
    simp only [List.mem_singleton] at ha hb
    exact absurd (ha.trans hb.symm) hab
  | _ :: _ :: _, _, _ =>
    simp only [List.length_cons]
    omega

/-- A task that may start and does not need itself lives in a plan of two tasks or more: it has a need, a task of the
plan, which is not the task itself. -/
theorem startsReady_two_tasks {s : State} {t : Task} (h : startsReady s t = true) (ht : t ∈ s.tasks)
    (hself : t.id ∉ t.needs) : 2 ≤ s.tasks.length := by
  have hne : t.needs ≠ [] := by
    have h' := h
    unfold startsReady at h'
    simp only [Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff] at h'
    exact h'.1.2
  obtain ⟨id, hid⟩ := List.exists_mem_of_ne_nil t.needs hne
  have hf : (taskIndex s.tasks id).2 = true := by
    have h1 := (startsReady_needs h id hid).1
    revert h1
    unfold taskOf
    cases taskIndex s.tasks id with
    | mk i ok => cases ok <;> simp
  have hlt := (C5Frames.taskIndex_found hf).1
  have huid := (C5Frames.taskIndex_found hf).2.2
  have hu : s.tasks.getD (taskIndex s.tasks id).1 default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt]
    exact List.getElem_mem hlt
  refine two_le_length_of_ne hu ht fun heq => hself ?_
  have htid : t.id = id := by
    rw [← heq]
    exact huid
  rw [htid]
  exact hid

/-- No children hold meets a start: where `t` may start in `s` and does not need itself, `childrenHold` reads false
for `t` in any stepping with as many tasks as `s` (the start pass keeps the task list's length). -/
theorem startsReady_no_children_hold {s : State} {t : Task} (h : startsReady s t = true) (ht : t ∈ s.tasks)
    (hself : t.id ∉ t.needs) (st : Stepping) (hl : st.s.tasks.length = s.tasks.length) («from» : Phase) :
    childrenHold st t «from» = false := by
  have h2 := startsReady_two_tasks h ht hself
  have hn : ¬ st.s.tasks.length ≤ 1 := by omega
  unfold childrenHold
  simp [hn]

/-- A start where `t` may start and its id is found, written out: the `start_task`, the moots of the starts still owed
to the task, the task put at its index as `startedTask`, and the join. -/
def startLeaf (s0 : State) (b : Stepping) (t : Task) : Stepping :=
  let ti := (taskIndex b.s.tasks t.id).1
  let cur := b.s.tasks.getD ti default
  let st := mootOwed (emit b (startEffect s0 t)).2 (fun o => o.task == cur.id) Core.EntrySuperseded
  (emit { st with s.tasks := putTask st.s.tasks ti (startedTask cur) } (startJoin (startedTask cur) (standing cur))).2

theorem startOne_eq {s0 : State} {b : Stepping} {t : Task} (hr : startsReady s0 t = true)
    (hf : (taskIndex b.s.tasks t.id).2 = true) : startOne s0 b t = startLeaf s0 b t := by
  unfold startOne startLeaf
  simp only [hr, hf, Bool.not_true, Bool.or_self, Bool.false_eq_true, ↓reduceIte]

/-- The statement a core start meets (LEGION's rule of 2026-12-18, agreed with the coordinator), of the start
function `start` from the stepping `b`, for the task `t` found at index `ti`: it owes no entry; it asks the task's
join. The task stands as `startedTask` leaves it (place 1, running, waiting for its join, its attempt raised, its Pass
and the rest as they were); every owed task stays owed from before, and none is owed to `t`; and the start's effects
are its `start_task`, its join (the attempt raised, place 1, no reason, not carried, moved back exactly where the task
ran before: a restart, Pass above 0) and moots, and nothing else: no `owe_task`, `await_agent` or `open`. -/
def AsksJoin (start : State → Stepping → Task → Stepping) (s0 : State) (b : Stepping) (t : Task) : Prop :=
  let ti := (taskIndex b.s.tasks t.id).1
  let cur := b.s.tasks.getD ti default
  let out := start s0 b t
  out.s.tasks.getD ti default = startedTask cur ∧
    (∀ o ∈ out.s.owed, o ∈ b.s.owed ∧ o.task ≠ t.id) ∧
    ∃ l, out.effects = b.effects ++ l ∧
      (∃ f ∈ l, f.kind = EffectStartTask ∧ f.step.task = t.id) ∧
      (∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = t.id ∧ f.join.attempt = cur.joinAttempt + 1 ∧
        f.join.place = 1 ∧ f.join.reason = "" ∧ f.join.carried = false ∧ f.join.movedBack = decide (0 < cur.pass)) ∧
      ∀ f ∈ l, f.kind = EffectStartTask ∨ f.kind = EffectMoot ∨ f.kind = EffectJoin

/-- A core start owes no entry; it asks the task's join: every start of a task that may start and whose id is found
meets `AsksJoin`. -/
theorem start_asks_join (s0 : State) (b : Stepping) (t : Task) (hr : startsReady s0 t = true)
    (hf : (taskIndex b.s.tasks t.id).2 = true) : AsksJoin startOne s0 b t := by
  have hlt := (C5Frames.taskIndex_found hf).1
  have hid := (C5Frames.taskIndex_found hf).2.2
  unfold AsksJoin
  rw [startOne_eq hr hf]
  unfold startLeaf
  dsimp only
  generalize (taskIndex b.s.tasks t.id).1 = ti at hlt hid ⊢
  simp only [emit_eq, mootOwed_eq]
  refine ⟨getD_set_self hlt, ?_, ?_⟩
  · intro o ho
    simp only [List.mem_filter, Bool.not_eq_true', beq_eq_false_iff_ne, ne_eq] at ho
    exact ⟨ho.1, by rw [← hid]; exact ho.2⟩
  · refine ⟨_, by simp only [List.append_assoc]; rfl, ⟨_, List.mem_append_left _ (List.mem_append_left _
      (List.mem_singleton_self _)), rfl, rfl⟩, ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, hid,
      rfl, rfl, rfl, rfl, rfl⟩, ?_⟩
    intro f hf
    simp only [List.mem_append, List.mem_singleton] at hf
    rcases hf with (rfl | hf) | rfl
    · exact Or.inl rfl
    · exact Or.inr (Or.inl (mem_emitted_moot hf).1)
    · exact Or.inr (Or.inr rfl)

/-- A start's written-out form moves the task at its index only. -/
theorem leaf_frame (s0 : State) (b : Stepping) (t : Task) :
    Frame (taskIndex b.s.tasks t.id).1 b (startLeaf s0 b t) := by
  have h0 : Frame (taskIndex b.s.tasks t.id).1 b (emit b (startEffect s0 t)).2 := (same_emit b _).whole.frame _
  have h1 := (rejoin_leaf (emit b (startEffect s0 t)).2 (taskIndex b.s.tasks t.id).1
    (fun o => o.task == (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default).id) Core.EntrySuperseded
    (startedTask (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default))
    (startJoin (startedTask (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default))
      (standing (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default))) rfl rfl rfl (P := True) trivial).1
  exact h0.trans h1

/-- One start keeps the task ids, appends to the effects, and leaves each task but the started one as it was or made
done; it starts a task only where it may start. -/
theorem startOne_frame (s0 : State) (b : Stepping) (t : Task) :
    Keep b (startOne s0 b t) ∧
      (startOne s0 b t = b ∨ startsReady s0 t = true ∧ (taskIndex b.s.tasks t.id).2 = true ∧
        Frame (taskIndex b.s.tasks t.id).1 b (startOne s0 b t)) := by
  by_cases hr : startsReady s0 t = true ∧ (taskIndex b.s.tasks t.id).2 = true
  · rw [startOne_eq hr.1 hr.2]
    have hF := leaf_frame s0 b t
    exact ⟨hF.1, Or.inr ⟨hr.1, hr.2, hF⟩⟩
  · have : startOne s0 b t = b := by
      unfold startOne
      rw [ite_eq_left]
      cases h1 : startsReady s0 t <;> cases h2 : (taskIndex b.s.tasks t.id).2 <;> simp_all
    rw [this]
    exact ⟨Keep.refl b, Or.inl rfl⟩

/-- The task of the pass at the index its id finds is the task itself, where the ids are distinct. -/
theorem index_self {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨k, hk, hkt⟩ := List.getElem_of_mem ht
  have hkP : l.getD k default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some, hkt]
  have h1 := C5Frames.taskIndex_nodup hN hk
  rw [hkP] at h1
  rw [h1]
  exact hkP

/-- The start pass keeps the task ids and appends to the effects, and leaves each task that may not start in the
state the pass begins with as it was or made done (`DoneOrSame`): a task starts only where it may start. -/
theorem startReady_frame (P : Stepping) (hN : (P.s.tasks.map (·.id)).Nodup) :
    Keep P (startReady P) ∧ ∀ i, startsReady P.s (P.s.tasks.getD i default) = false →
      DoneOrSame (P.s.tasks.getD i default) ((startReady P).s.tasks.getD i default) := by
  unfold startReady
  split
  · exact ⟨Keep.refl P, fun _ _ => DoneOrSame.refl _⟩
  refine foldl_mem_inv _ _ _ (fun b => Keep P b ∧ ∀ i, startsReady P.s (P.s.tasks.getD i default) = false →
      DoneOrSame (P.s.tasks.getD i default) (b.s.tasks.getD i default))
    ⟨Keep.refl P, fun _ _ => DoneOrSame.refl _⟩ fun t ht b ⟨hk, hb⟩ => ?_
  obtain ⟨hk1, h1 | ⟨hready, hf, hF⟩⟩ := startOne_frame P.s b t
  · rw [h1]; exact ⟨hk, hb⟩
  · refine ⟨hk.trans hk1, fun i hi => ?_⟩
    have hne : i ≠ (taskIndex b.s.tasks t.id).1 := by
      rintro rfl
      rw [C5Frames.taskIndex_ids hk.2.2.1, index_self hN ht, hready] at hi
      exact absurd hi (by decide)
    exact (hb i hi).trans (hF.2 i hne)

/-- An id of a task of the list is found. -/
theorem taskIndex_found_of_mem {l : List Task} {id : String} (hm : id ∈ l.map (·.id)) : (taskIndex l id).2 = true := by
  rw [C5Frames.taskIndex_eq]
  cases hf : l.findIdx? (fun t => t.id == id) with
  | some j => rfl
  | none =>
    exfalso
    rw [List.findIdx?_eq_none_iff] at hf
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hm
    simpa using hf u hu

/-- What the start pass emits for a task `t`: its `start_task` and its join (place 1, no reason, not carried). -/
def StartedIn (effs : List Effect) (t : Task) : Prop :=
  (∃ f ∈ effs, f.kind = EffectStartTask ∧ f.step.task = t.id) ∧
    ∃ f ∈ effs, f.kind = EffectJoin ∧ f.join.task = t.id ∧ f.join.place = 1 ∧ f.join.reason = "" ∧
      f.join.carried = false

theorem StartedIn.append {l : List Effect} {t : Task} (h : StartedIn l t) (l' : List Effect) : StartedIn (l ++ l') t :=
  ⟨let ⟨f, hf, h1⟩ := h.1; ⟨f, List.mem_append_left _ hf, h1⟩,
   let ⟨f, hf, h1⟩ := h.2; ⟨f, List.mem_append_left _ hf, h1⟩⟩

/-- One start from a stepping that keeps the pass's task ids: a task of the pass that may start is found, and the
start emits its `start_task` and asks its join. -/
theorem startOne_emits (s0 : State) (b : Stepping) (t : Task) (hm : t.id ∈ b.s.tasks.map (·.id))
    (hr : startsReady s0 t = true) : StartedIn (startOne s0 b t).effects t := by
  have hf : (taskIndex b.s.tasks t.id).2 = true := taskIndex_found_of_mem hm
  obtain ⟨-, -, l, hl, ⟨f, hf1, hf2⟩, ⟨g, hg1, hg2, hg3, -, hg4, hg5, hg6, -⟩, -⟩ := start_asks_join s0 b t hr hf
  rw [hl]
  exact ⟨⟨f, List.mem_append_right _ hf1, hf2⟩, ⟨g, List.mem_append_right _ hg1, hg2, hg3, hg4, hg5, hg6⟩⟩

/-- Where the issue is in the workflow and its tree does not linger, the start pass starts each task that may start:
it emits its `start_task` and asks its join (place 1, no reason, not carried). A task that waits for its needs, each
ready, does not wait for ever. -/
theorem startReady_starts (P : Stepping) (hN : (P.s.tasks.map (·.id)).Nodup)
    (hw : (P.s.outOfWorkflow || P.s.lingers) = false) (t : Task) (ht : t ∈ P.s.tasks)
    (hr : startsReady P.s t = true) : StartedIn (startReady P).effects t := by
  unfold startReady
  rw [ite_eq_right (by simp [hw])]
  have key : ∀ (L : List Task) (b : Stepping), Keep P b → (∀ x ∈ L, x ∈ P.s.tasks) →
      (StartedIn b.effects t ∨ t ∈ L) → StartedIn (L.foldl (startOne P.s) b).effects t := by
    intro L
    induction L with
    | nil =>
      intro b _ _ h
      rcases h with h | h
      · exact h
      · exact absurd h List.not_mem_nil
    | cons x L ih =>
      intro b hk hL h
      rw [List.foldl_cons]
      have hk1 := (startOne_frame P.s b x).1
      refine ih _ (hk.trans hk1) (fun y hy => hL y (List.mem_cons_of_mem _ hy)) ?_
      rcases h with h | h
      · obtain ⟨l, hl⟩ := hk1.2.2.2
        exact Or.inl (by rw [hl]; exact h.append l)
      · rcases List.mem_cons.mp h with heq | h
        · subst heq
          exact Or.inl (startOne_emits P.s b t (by rw [hk.2.2.1]; exact List.mem_map_of_mem ht) hr)
        · exact Or.inr h
  exact key _ P (Keep.refl P) (fun _ h => h) (Or.inr ht)

/-- info: 'Workflow.StartRules.needReady_merging' depends on axioms: [propext] -/
#guard_msgs in #print axioms needReady_merging
/-- info: 'Workflow.StartRules.startsReady_needs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startsReady_needs
/-- info: 'Workflow.StartRules.start_asks_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_asks_join
/-- info: 'Workflow.StartRules.startReady_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startReady_frame
/-- info: 'Workflow.StartRules.startReady_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startReady_starts
/-- info: 'Workflow.StartRules.startsReady_no_children_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startsReady_no_children_hold

end StartRules

end Workflow
