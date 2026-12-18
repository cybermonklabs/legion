import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.C5Frames

/-!
# The start of a task that waits for its needs (LEGION's rule of 2026-12-17 23:11Z, item 2; the spec's R7)

"Legion starts a task when each task that it needs passed its last step. Where a task that it needs merges by itself,
a task that attests that task starts then too, and any other task starts when that merge is on main." The copy's
`startReady`, the settle's last pass, starts each task of the state the pass begins with (`P`) that may start
(`startsReady`: it stands before its first step, running, waiting for nothing, and each need is ready, `needReady`)
as a core move: a `start_task`, then the entry of its first place (`startOne`, LEGION's plan p-several-merges v98,
2026-12-18 01:54Z).

- `needReady_merging`: a need that merges by itself and that the task does not attest is ready only where its work is
  on main (`onMain`).
- `startsReady_needs`: a task that may start has each of its needs, a task of the plan, ready.
- `startReady_frame`: the start pass keeps the task ids and appends to the effects, and leaves each task that may not
  start as it was or made done (`DoneOrSame`): a task starts only where it may start.
- `startReady_starts`: where the issue is in the workflow and its tree does not linger, each task that may start is
  started: the pass emits its `start_task`. No such task waits for ever.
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

/-- The stepping a start enters its task from: its `start_task` emitted, its task put at its index at place 1. -/
def entryFrom (s0 : State) (b : Stepping) (t : Task) : Stepping :=
  { (emit b (startEffect s0 t)).2 with
    s.tasks := putTask b.s.tasks (taskIndex b.s.tasks t.id).1
      { b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default with «at» := 1 } }

/-- The task a start enters. -/
def entered (b : Stepping) (t : Task) : Task :=
  { b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default with «at» := 1 }

/-- A start where `t` may start and its id is found: the entry of its task at place 1 from `entryFrom`. -/
theorem startOne_eq {s0 : State} {b : Stepping} {t : Task} (hr : startsReady s0 t = true)
    (hf : (taskIndex b.s.tasks t.id).2 = true) :
    startOne s0 b t = enter (entryFrom s0 b t) (entered b t) false default "" default := by
  unfold startOne
  simp only [hr, hf, Bool.not_true, Bool.or_self, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- The entry a start makes keeps the task ids and appends to the effects, after the `start_task`, and leaves each
task but the started one as it was or made done. -/
theorem entry_frame {s0 : State} {b : Stepping} {t : Task} (hf : (taskIndex b.s.tasks t.id).2 = true)
    (hN : (b.s.tasks.map (·.id)).Nodup) :
    Frame (taskIndex b.s.tasks t.id).1 b (enter (entryFrom s0 b t) (entered b t) false default "" default) ∧
      ∃ l, (enter (entryFrom s0 b t) (entered b t) false default "" default).effects =
        b.effects ++ [{ startEffect s0 t with id := b.s.lastEffect + 1 }] ++ l := by
  have hlt := (C5Frames.taskIndex_found hf).1
  have hX : Frame (taskIndex b.s.tasks t.id).1 b (entryFrom s0 b t) :=
    frame_of_set (entered b t) rfl rfl rfl rfl
      ⟨_, by show (emit b (startEffect s0 t)).2.effects = _; rw [emit_eq]⟩
  have hN1 : ((entryFrom s0 b t).s.tasks.map (·.id)).Nodup :=
    (congrArg List.Nodup (map_id_set (l := b.s.tasks) (i := (taskIndex b.s.tasks t.id).1) (x := entered b t) rfl)).mpr
      hN
  have hfX : taskIndex (entryFrom s0 b t).s.tasks (entered b t).id = ((taskIndex b.s.tasks t.id).1, true) := by
    have hlt' : (taskIndex b.s.tasks t.id).1 < (entryFrom s0 b t).s.tasks.length := by
      show _ < (b.s.tasks.set _ _).length
      rw [List.length_set]; exact hlt
    have h1 := C5Frames.taskIndex_nodup hN1 hlt'
    have h2 : (entryFrom s0 b t).s.tasks.getD (taskIndex b.s.tasks t.id).1 default = entered b t :=
      getD_set_self hlt
    rw [h2] at h1
    exact h1
  have hE := frame_enter (entryFrom s0 b t) (entered b t) false default "" default (by rw [hfX]) hN1
  rw [show (taskIndex (entryFrom s0 b t).s.tasks (entered b t).id).1 = (taskIndex b.s.tasks t.id).1 by
    rw [hfX]] at hE
  refine ⟨hX.trans hE, ?_⟩
  obtain ⟨l, hl⟩ := hE.1.2.2.2
  exact ⟨l, by rw [hl]; show (emit b _).2.effects ++ l = _; rw [emit_eq]⟩

/-- One start keeps the task ids, appends to the effects, and leaves each task but the started one as it was or made
done; it starts a task only where it may start. -/
theorem startOne_frame (s0 : State) (b : Stepping) (t : Task) (hN : (b.s.tasks.map (·.id)).Nodup) :
    Keep b (startOne s0 b t) ∧
      (startOne s0 b t = b ∨ startsReady s0 t = true ∧ (taskIndex b.s.tasks t.id).2 = true ∧
        Frame (taskIndex b.s.tasks t.id).1 b (startOne s0 b t)) := by
  by_cases hr : startsReady s0 t = true ∧ (taskIndex b.s.tasks t.id).2 = true
  · rw [startOne_eq hr.1 hr.2]
    have hF := (entry_frame (s0 := s0) hr.2 hN).1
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
  have hNb : (b.s.tasks.map (·.id)).Nodup := by rw [hk.2.2.1]; exact hN
  obtain ⟨hk1, h1 | ⟨hready, hf, hF⟩⟩ := startOne_frame P.s b t hNb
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

/-- One start from a stepping that keeps the pass's task ids: a task of the pass that may start is found, and the
start emits its `start_task`. -/
theorem startOne_emits (s0 : State) (b : Stepping) (t : Task) (hN : (b.s.tasks.map (·.id)).Nodup)
    (hm : t.id ∈ b.s.tasks.map (·.id)) (hr : startsReady s0 t = true) :
    ∃ f ∈ (startOne s0 b t).effects, f.kind = EffectStartTask ∧ f.step.task = t.id := by
  have hf : (taskIndex b.s.tasks t.id).2 = true := taskIndex_found_of_mem hm
  rw [startOne_eq hr hf]
  obtain ⟨l, hl⟩ := (entry_frame (s0 := s0) hf hN).2
  exact ⟨{ startEffect s0 t with id := b.s.lastEffect + 1 }, by rw [hl]; simp, rfl, rfl⟩

/-- Where the issue is in the workflow and its tree does not linger, the start pass starts each task that may start:
it emits its `start_task`. A task that waits for its needs, each ready, does not wait for ever. -/
theorem startReady_starts (P : Stepping) (hN : (P.s.tasks.map (·.id)).Nodup)
    (hw : (P.s.outOfWorkflow || P.s.lingers) = false) (t : Task) (ht : t ∈ P.s.tasks)
    (hr : startsReady P.s t = true) :
    ∃ f ∈ (startReady P).effects, f.kind = EffectStartTask ∧ f.step.task = t.id := by
  unfold startReady
  rw [ite_eq_right (by simp [hw])]
  have key : ∀ (L : List Task) (b : Stepping), Keep P b → (∀ x ∈ L, x ∈ P.s.tasks) →
      ((∃ f ∈ b.effects, f.kind = EffectStartTask ∧ f.step.task = t.id) ∨ t ∈ L) →
      ∃ f ∈ (L.foldl (startOne P.s) b).effects, f.kind = EffectStartTask ∧ f.step.task = t.id := by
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
      have hNb : (b.s.tasks.map (·.id)).Nodup := by rw [hk.2.2.1]; exact hN
      have hk1 := (startOne_frame P.s b x hNb).1
      refine ih _ (hk.trans hk1) (fun y hy => hL y (List.mem_cons_of_mem _ hy)) ?_
      rcases h with ⟨f, hf, hfk⟩ | h
      · obtain ⟨l, hl⟩ := hk1.2.2.2
        exact Or.inl ⟨f, by rw [hl]; exact List.mem_append_left _ hf, hfk⟩
      · rcases List.mem_cons.mp h with heq | h
        · obtain ⟨f, hf, hk', ht'⟩ :=
            startOne_emits P.s b x hNb (by rw [hk.2.2.1, ← heq]; exact List.mem_map_of_mem ht) (heq ▸ hr)
          exact Or.inl ⟨f, hf, hk', by rw [ht', ← heq]⟩
        · exact Or.inr h
  exact key _ P (Keep.refl P) (fun _ h => h) (Or.inr ht)

/-- info: 'Workflow.StartRules.needReady_merging' depends on axioms: [propext] -/
#guard_msgs in #print axioms needReady_merging
/-- info: 'Workflow.StartRules.startsReady_needs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startsReady_needs
/-- info: 'Workflow.StartRules.startReady_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startReady_frame
/-- info: 'Workflow.StartRules.startReady_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startReady_starts

end StartRules

end Workflow
