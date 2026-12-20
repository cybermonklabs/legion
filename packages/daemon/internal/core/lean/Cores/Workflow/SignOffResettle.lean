import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5Reach
import Cores.Workflow.WaitsFrame

/-!
# The sign-off pass's re-settle (INFRA-6532 S4)

Go's `settleSignOffs` (`core/workflow/settle.go`, 5d279d34) runs, after its loop and on a plan that attests, the
attestation settle again (`settleAttestationOf`) for each task the loop moved, on the state the loop left. The copy's
`settleSignOffs` (Step.lean) is its loop (`signOffLoop`), the ids of the tasks the loop moved (`signOffMoved`, the same
loop keeping each moved task's id) and that re-settle (`resettleMoved`).

Every proof that a property survives the pass reads it here, once:

- `settleAttestationOf_cases`: one re-settle leaves the stepping, rejoins the task at its index, or moves the task,
  which, as the settled state holds it, runs, waits for its attestation and stands at a step.
- `signOffMoved_nodup`: the ids the loop moved are distinct, where the tasks' ids are.
- `resettleMoved_induct`: a property a rejoin keeps at an index of the list, and a move keeps of the task at its index,
  running and waiting for its attestation at a step, survives the re-settle: the task each re-settle reads is the
  settled one, the one at its index, since each
  earlier re-settle wrote only its own task but for tasks it made done from passed (`SettleFrame.rejoin_frame`,
  `SettleFrame.moveOn_frame`).
- `settleSignOffs_induct`: a property the loop keeps, and the re-settle keeps, survives the pass.
-/

namespace Workflow.SignOffResettle

open SettleFrame

/-- `SettleFrame.forIn_pos` read through a conclusion `Q`, so that the loop's body is the goal's. -/
theorem forIn_pos_of {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b')
    (hQ : ∀ b, P l.length b → Q b) : Q (forIn l init f).run :=
  hQ _ (forIn_pos l init f P h0 hs)

theorem getD_range' {s k step n : Nat} (hn : n < (List.range' s k step).length) :
    (List.range' s k step).getD n default = s + step * n := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some, List.getElem_range']

/-- A move the gate holds writes the task's wait and heads alone: it keeps its place. -/
theorem moveOn_held_at {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hp : (passAttested x j).1 = true) :
    ((moveOn x j c n w).s.tasks.getD j default).«at» = ((passAttested x j).2.s.tasks.getD j default).«at» := by
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp
  obtain ⟨held, st1⟩ := q
  dsimp only at hp ⊢
  subst hp
  simp only [↓reduceIte]
  split
  · rw [emit_eq]
  · rfl

/-- A move the gate holds keeps the task's line. -/
theorem moveOn_held_line {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hp : (passAttested x j).1 = true) :
    ((moveOn x j c n w).s.tasks.getD j default).line = ((passAttested x j).2.s.tasks.getD j default).line := by
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp
  obtain ⟨held, st1⟩ := q
  dsimp only at hp ⊢
  subst hp
  simp only [↓reduceIte]
  split
  · rw [emit_eq]
  · rfl

/-- What one re-settle does: nothing, a rejoin at the task's index, or a move of the task, which, as `settled` holds
it, runs, waits for its attestation and stands at a step. -/
theorem settleAttestationOf_cases (settled : State) (t : Task) (st : Stepping) :
    settleAttestationOf settled t st = st ∨
    settleAttestationOf settled t st = rejoinAttester st (taskIndex st.s.tasks t.id).1 ∨
    t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
      ∃ (p : Phase) (c : Handoff) (e : Notice) (w : StepRecord), p = (stepAt t t.«at»).1.phase ∧
        settleAttestationOf settled t st =
          acceptedMove p t st.effects.length (moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  unfold settleAttestationOf
  simp only [Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | exact Or.inr (Or.inl rfl)
    | (refine Or.inr (Or.inr ⟨?_, ?_, ?_, _, _, _, _, ?_, rfl⟩) <;> simp_all)

/-- Where no task of the stepping stands signed off, the pass's loop moves nothing: each task the loop reads is the
one it started with (the loop writes only the task it moves), and none is signed off. -/
theorem signOffMoved_none (st : Stepping)
    (hn : ∀ k, k < st.s.tasks.length → signedOff st.s (st.s.tasks.getD k default) = false) :
    signOffMoved st = [] := by
  unfold signOffMoved signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
    [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun _ (r : Stepping × List String) => r.1 = st ∧ r.2 = [])
    (fun r => r.2 = []) ⟨rfl, rfl⟩ ?_ (fun _ hb => hb.2)
  intro n hn' r ⟨hI, hL⟩
  have hn'' : n < st.s.tasks.length := by rw [← hr]; exact hn'
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD n default = n := by
    rw [getD_range' hn']
    simp
  rw [hel]
  try dsimp only
  subst hI
  rw [hn n hn'']
  exact ⟨_, rfl, rfl, hL⟩

/-- The ids the sign-off pass's loop moved are distinct, where the tasks' ids are: each is the id of a task at its own
index of the loop, in task order. -/
theorem signOffMoved_nodup (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : (signOffMoved st).Nodup := by
  unfold signOffMoved signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · exact List.nodup_nil
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).length = st.s.tasks.length := by
    simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun n (r : Stepping × List String) =>
      r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ r.2.Sublist ((st.s.tasks.map (·.id)).take n))
    (fun r => r.2.Nodup) ⟨rfl, List.nil_sublist _⟩ ?_ ?_
  · 
      intro n hn r ⟨hI, hS⟩
      have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
      have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).getD n default = n := by
        rw [getD_range' hn]
        simp
      rw [hel]
      have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
      have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
      have hid : (r.1.s.tasks.getD n default).id = (st.s.tasks.map (·.id)).getD n default := by
        rw [getD_id hI n]
        simp [List.getD_eq_getElem?_getD, hn']
      have htake : (st.s.tasks.map (·.id)).take (n + 1) =
          (st.s.tasks.map (·.id)).take n ++ [(st.s.tasks.map (·.id)).getD n default] := by
        rw [List.take_add_one]
        simp [List.getD_eq_getElem?_getD, hn']
      try dsimp only
      split
      · exact ⟨_, rfl, hI, hS.trans (List.take_sublist_take_left (Nat.le_succ n))⟩
      · refine ⟨_, rfl, ?_, ?_⟩
        · rw [acceptedMove_s]
          exact (moveOn_frame r.1 n _ _ _ hlt hNr).1.1.2.2.1.trans hI
        · rw [htake, hid]
          exact hS.append (List.Sublist.refl _)
  · rintro r ⟨-, h2⟩
    rw [hr, List.take_of_length_le (by simp)] at h2
    exact hN.sublist h2

/-- What the sign-off pass's loop knows of a task it moved: the task stood signed off at its owner's acceptance in the
loop's input, and where it still runs and waits for its attestation in the loop's output, the merge's gate held it
there, at the place it stood at, with its line. -/
def MovedShape (a b : Stepping) (id : String) : Prop :=
  ∃ t0 ∈ a.s.tasks, t0.id = id ∧ t0.state = TaskRunning ∧ t0.wait = "" ∧
    (stepAt t0 t0.«at»).1.phase = Accepting ∧
    ((b.s.tasks.getD (taskIndex b.s.tasks id).1 default).state = TaskRunning →
      (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).wait = WaitAttestation →
      (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).«at» = t0.«at» ∧
        (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).line = t0.line)

/-- **Every task the loop moved stood signed off at its owner's acceptance**, and where the loop's output still has it
running and waiting for its attestation, it stands at that acceptance with its line (`WaitsFrame.moveOn_wait`: the
merge's gate is the one write of `WaitAttestation`, and a gate that holds keeps the place and the line). -/
theorem signOffLoop_moved (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ id ∈ signOffMoved st, MovedShape st (signOffLoop st) id := by
  unfold signOffMoved signOffLoop signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · exact fun _ h => absurd h (by simp)
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun n (r : Stepping × List String) =>
      (∀ j, n ≤ j → DoneOrSame (st.s.tasks.getD j default) (r.1.s.tasks.getD j default)) ∧
        r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        r.2.Sublist ((st.s.tasks.map (·.id)).take n) ∧
        ∀ id ∈ r.2, MovedShape st r.1 id)
    (fun r => ∀ id ∈ r.2, MovedShape st r.1 id)
    ⟨fun _ _ => DoneOrSame.refl _, rfl, List.nil_sublist _, fun _ h => absurd h (by simp)⟩ ?_ (fun _ hb => hb.2.2.2)
  intro n hn r ⟨hD, hI, hS, hM⟩
  have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD n default = n := by
    rw [getD_range' hn]
    simp
  rw [hel]
  have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
  have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
  have hidn : (r.1.s.tasks.getD n default).id = (st.s.tasks.map (·.id)).getD n default := by
    rw [getD_id hI n]
    simp [List.getD_eq_getElem?_getD, hn']
  have htake : (st.s.tasks.map (·.id)).take (n + 1) =
      (st.s.tasks.map (·.id)).take n ++ [(st.s.tasks.map (·.id)).getD n default] := by
    rw [List.take_add_one]
    simp [List.getD_eq_getElem?_getD, hn']
  try dsimp only
  split
  · refine ⟨_, rfl, fun j hj => hD j (by omega), hI, hS.trans (List.take_sublist_take_left (Nat.le_succ n)), hM⟩
  rename_i hsigned
  have hs : signedOff r.1.s (r.1.s.tasks.getD n default) = true := by simpa using hsigned
  have hsf : (stepAt (r.1.s.tasks.getD n default) (r.1.s.tasks.getD n default).«at»).2 = true ∧
      (r.1.s.tasks.getD n default).state = TaskRunning ∧ (r.1.s.tasks.getD n default).wait = "" ∧
      (stepAt (r.1.s.tasks.getD n default) (r.1.s.tasks.getD n default).«at»).1.phase = Accepting := by
    unfold signedOff at hs
    generalize stepAt (r.1.s.tasks.getD n default) (r.1.s.tasks.getD n default).«at» = p at hs ⊢
    obtain ⟨step, ok⟩ := p
    simp only [Bool.and_eq_true, beq_iff_eq] at hs
    exact ⟨hs.1.1.1.1, hs.1.1.1.2, hs.1.1.2, hs.1.2⟩
  -- the loop has not changed this task: a task it made done does not run
  have hsame : r.1.s.tasks.getD n default = st.s.tasks.getD n default := by
    rcases hD n (Nat.le_refl n) with h0 | ⟨-, h0⟩
    · exact h0
    · rw [h0] at hsf
      have hdone : (TaskDone : String) = TaskRunning := by simpa using hsf.2.1
      exact absurd hdone (by decide)
  refine ⟨_, rfl, ?_⟩
  refine (?key : ∀ (c : Handoff) (nt : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
    (∀ j, n + 1 ≤ j → DoneOrSame (st.s.tasks.getD j default)
        ((acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.getD j default)) ∧
      (acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (r.2 ++ [(r.1.s.tasks.getD n default).id]).Sublist ((st.s.tasks.map (·.id)).take (n + 1)) ∧
      ∀ id ∈ r.2 ++ [(r.1.s.tasks.getD n default).id],
        MovedShape st (acceptedMove p t k (moveOn r.1 n c nt w)) id) _ _ _ _ _ _
  intro c nt w p t k
  have hmv : (acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.map (·.id) = r.1.s.tasks.map (·.id) := by
    rw [acceptedMove_s]
    exact (moveOn_frame r.1 n c nt w hlt hNr).1.1.2.2.1
  have hfr : ∀ j, j ≠ n → DoneOrSame (r.1.s.tasks.getD j default)
      ((acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.getD j default) := by
    intro j hj
    rw [acceptedMove_s]
    exact (moveOn_frame r.1 n c nt w hlt hNr).1.2 j hj
  have hNb : ((acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.map (·.id)).Nodup := by rw [hmv]; exact hNr
  have hlb : n < (acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.length := by
    rw [length_of_ids hmv]; exact hlt
  refine ⟨fun j hj => (hD j (by omega)).trans (hfr j (by omega)), hmv.trans hI, ?_, ?_⟩
  · rw [htake, hidn]
    exact hS.append (List.Sublist.refl _)
  · intro id hid
    rcases List.mem_append.mp hid with hid | hid
    · obtain ⟨t0, ht0, hid0, hrun0, hw00, hph0, himp⟩ := hM id hid
      refine ⟨t0, ht0, hid0, hrun0, hw00, hph0, ?_⟩
      rw [C5Frames.taskIndex_ids hmv id]
      have hlti : (taskIndex r.1.s.tasks id).1 < n := by
        obtain ⟨k0, hk0, hke⟩ := List.getElem_of_mem (hS.mem hid)
        have hlen : ((st.s.tasks.map (·.id)).take n).length = min n st.s.tasks.length := by simp
        have hkn : k0 < n := by
          rw [hlen] at hk0
          omega
        have hkst : k0 < st.s.tasks.length := by
          rw [hlen] at hk0
          omega
        have hkl : k0 < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hkst
        have hid2 : (r.1.s.tasks.getD k0 default).id = id := by
          rw [getD_id hI k0, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hkst]
          simpa [List.getElem_take] using hke
        have hti := taskIndex_nodup hNr hkl
        rw [hid2] at hti
        rw [hti]
        exact hkn
      intro hrun hwt
      rcases hfr (taskIndex r.1.s.tasks id).1 (by omega) with h0 | ⟨-, h0⟩
      · rw [h0] at hrun hwt ⊢
        exact himp hrun hwt
      · rw [h0] at hrun
        have hdone : (TaskDone : String) = TaskRunning := by simpa using hrun
        exact absurd hdone (by decide)
    · have hideq : id = (r.1.s.tasks.getD n default).id := List.mem_singleton.mp hid
      subst hideq
      refine ⟨st.s.tasks.getD n default, WaitsFrame.getD_mem hn', by rw [hsame], ?_, ?_, ?_, ?_⟩
      · rw [← hsame]; exact hsf.2.1
      · rw [← hsame]; exact hsf.2.2.1
      · rw [← hsame]; exact hsf.2.2.2
      · have hid' : ((acceptedMove p t k (moveOn r.1 n c nt w)).s.tasks.getD n default).id =
            (r.1.s.tasks.getD n default).id := getD_id hmv n
        have hix := taskIndex_nodup hNb hlb
        rw [hid'] at hix
        rw [hix]
        intro hrun hwt
        rw [acceptedMove_s] at hrun hwt ⊢
        have hheld := WaitsFrame.moveOn_wait hlt hNr hsf.2.2.1 hrun hwt
        rw [← hsame]
        exact ⟨(moveOn_held_at hheld).trans (C5Reach.passAttested_at r.1 n hlt),
          (moveOn_held_line hheld).trans (C5Reach.passAttested_line r.1 n hlt)⟩

/-- **The re-settle under a reference, keeping every property a rejoin keeps at an index of the list and a move keeps
of a running task waiting for its attestation at a step**, from the stepping `st` whose state the re-settle reads.
The reference `r` moves with the walk, and `touched r i` says it no longer holds its first task at index `i`. Each
case reads that its own index is untouched, which rests on the ids being distinct (`hM`; for the sign-off pass that
is `signOffMoved_nodup`): the pass re-settles each id once, and a rejoin's `SettleAttest.Rejoined` raises the task's
`pass` and `joinAttempt`, so a second rejoin of one index would not hold the reference. -/
theorem resettleMoved_ref {ρ : Type} (K : ρ → Stepping → Prop) {moved : List String} (st : Stepping)
    (touched : ρ → Nat → Prop)
    (hRej : ∀ (b : Stepping) (ti : Nat) (r : ρ),
      K r b → ti < b.s.tasks.length → b.s.tasks.map (·.id) = st.s.tasks.map (·.id) →
      (b.s.tasks.getD ti default).id ∈ moved → ¬ touched r ti →
      ∃ r', K r' (rejoinAttester b ti) ∧ ∀ i, touched r' i → touched r i ∨ i = ti)
    (hMove : ∀ (b : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (t : Task) (r : ρ),
      K r b → ti < b.s.tasks.length → (b.s.tasks.map (·.id)).Nodup →
      b.s.tasks.map (·.id) = st.s.tasks.map (·.id) → b.s.tasks.getD ti default = t →
      t.id ∈ moved → st.s.tasks.getD ti default = t →
      t.state = TaskRunning → t.wait = WaitAttestation → (stepAt t t.«at»).2 = true →
      ¬ touched r ti →
      ∃ r', K r' (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length (moveOn b ti c n w)) ∧
        ∀ i, touched r' i → touched r i ∨ i = ti)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hM : moved.Nodup) (r0 : ρ) (h : K r0 st)
    (h0 : ∀ i, ¬ touched r0 i) :
    ∃ r, K r (resettleMoved st.s moved st) := by
  unfold resettleMoved
  dsimp only [Id.run, pure, bind]
  refine forIn_pos_of moved st _
    (fun n b => ∃ r, K r b ∧
      (∀ i, touched r i → ∃ u ∈ moved.take n, (taskIndex st.s.tasks u).2 = true ∧ (taskIndex st.s.tasks u).1 = i) ∧
      b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ i, (st.s.tasks.getD i default).id ∈ moved.drop n →
        DoneOrSame (st.s.tasks.getD i default) (b.s.tasks.getD i default))
    (fun b => ∃ r, K r b) ⟨r0, h, fun i hi => absurd hi (h0 i), rfl, fun _ _ => DoneOrSame.refl _⟩ ?_
    (fun _ hb => ⟨hb.choose, hb.choose_spec.1⟩)
  · 
      intro n hn b ⟨r, hK, hT, hI, hD⟩
      have hdrop : moved.drop n = moved.getD n default :: moved.drop (n + 1) := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
        exact List.drop_eq_getElem_cons hn
      have hnot : moved.getD n default ∉ moved.drop (n + 1) := by
        have := hM.sublist (List.drop_sublist n moved)
        rw [hdrop] at this
        exact (List.nodup_cons.mp this).1
      have hsub : ∀ x, x ∈ moved.drop (n + 1) → x ∈ moved.drop n := fun x hx => by
        rw [hdrop]; exact List.mem_cons_of_mem _ hx
      have htake_succ : moved.take (n + 1) = moved.take n ++ [moved.getD n default] := by
        rw [List.take_add_one, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
        simp
      have hmemn : moved.getD n default ∈ moved := WaitsFrame.getD_mem hn
      have hkeep_touch : ∀ (r' : ρ),
          (∀ i, touched r' i → ∃ u ∈ moved.take n, (taskIndex st.s.tasks u).2 = true ∧
            (taskIndex st.s.tasks u).1 = i) →
          ∀ i, touched r' i → ∃ u ∈ moved.take (n + 1), (taskIndex st.s.tasks u).2 = true ∧
            (taskIndex st.s.tasks u).1 = i := by
        intro r' hr' i hi
        obtain ⟨u, hu, hui⟩ := hr' i hi
        exact ⟨u, (List.take_sublist_take_left (Nat.le_succ n)).mem hu, hui⟩
      have hNb : (b.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
      -- after a write at `ti` that frames the rest, the invariant holds at `n + 1`
      have frame_next : ∀ (b' : Stepping) (ti : Nat), Frame ti b b' →
          (b.s.tasks.getD ti default).id = moved.getD n default →
          (b'.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
            ∀ i, (st.s.tasks.getD i default).id ∈ moved.drop (n + 1) →
              DoneOrSame (st.s.tasks.getD i default) (b'.s.tasks.getD i default)) := by
        intro b' ti hfr hti
        refine ⟨hfr.1.2.2.1.trans hI, fun i hi => ?_⟩
        have hne : i ≠ ti := by
          rintro rfl
          rw [← getD_id hI i, hti] at hi
          exact hnot hi
        exact (hD i (hsub _ hi)).trans (hfr.2 i hne)
      try dsimp only
      generalize hto : taskOf st.s.tasks (moved.getD n default) = q
      obtain ⟨t, ok⟩ := q
      cases ok
      · simp only [Bool.false_eq_true, ↓reduceIte]
        exact ⟨_, rfl, r, hK, hkeep_touch r hT, hI, fun i hi => hD i (hsub _ hi)⟩
      · -- the task the re-settle reads: the settled one, found by its id
        have hfound : (taskIndex st.s.tasks (moved.getD n default)).2 = true := by
          unfold taskOf at hto
          dsimp only at hto
          split at hto
          · assumption
          · simp at hto
        have ht : t = st.s.tasks.getD (taskIndex st.s.tasks (moved.getD n default)).1 default := by
          unfold taskOf at hto
          dsimp only at hto
          rw [if_pos hfound] at hto
          exact (Prod.mk.inj hto).1.symm
        have htid : t.id = moved.getD n default := by rw [ht]; exact SettleFrame.taskIndex_found hfound
        have hix : taskIndex b.s.tasks t.id = taskIndex st.s.tasks (moved.getD n default) := by
          rw [htid]; exact C5Frames.taskIndex_ids hI _
        have hti_st : (taskIndex st.s.tasks (moved.getD n default)).1 < st.s.tasks.length :=
          taskIndex_bound hfound
        have hti : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length := by
          rw [hix, length_of_ids hI]; exact hti_st
        have hbid : (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default).id = moved.getD n default := by
          rw [hix, getD_id hI]; exact SettleFrame.taskIndex_found hfound
        -- the id this step re-settles comes after the ids before it (`hM`), so its index is untouched
        have hfresh : ¬ touched r (taskIndex st.s.tasks (moved.getD n default)).1 := by
          intro hc
          obtain ⟨u, hu, hu2, hui⟩ := hT _ hc
          have heq : u = moved.getD n default := by
            have h1 := SettleFrame.taskIndex_found hu2
            have h2 := SettleFrame.taskIndex_found hfound
            rw [hui] at h1
            exact h1.symm.trans h2
          rw [heq] at hu
          have hsplit : moved = moved.take n ++ moved.drop n := (List.take_append_drop n moved).symm
          rw [hsplit] at hM
          exact (List.nodup_append.mp hM).2.2 _ hu _ (by rw [hdrop]; exact List.mem_cons_self) rfl
        simp only [↓reduceIte]
        rcases settleAttestationOf_cases st.s t b with he | he | ⟨hr, hw, hok, p, c, e, w, hp, he⟩ <;> rw [he]
        · exact ⟨_, rfl, r, hK, hkeep_touch r hT, hI, fun i hi => hD i (hsub _ hi)⟩
        · obtain ⟨r', hK', hT'⟩ := hRej b _ r hK hti hI (by rw [hbid]; exact hmemn)
            (by rw [hix]; exact hfresh)
          refine ⟨_, rfl, r', hK', fun i hi => ?_, frame_next _ _ (rejoin_frame b _).1 hbid⟩
          rcases hT' i hi with hc | hc
          · exact hkeep_touch r hT i hc
          · exact ⟨moved.getD n default, by rw [htake_succ]; exact List.mem_append_right _ (List.mem_singleton_self _),
              hfound, by rw [hc, hix]⟩
        · -- the current task at its index is the settled task, which runs
          have hcur : b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = t := by
            rw [hix]
            have hd := hD (taskIndex st.s.tasks (moved.getD n default)).1 (by
              rw [SettleFrame.taskIndex_found hfound, hdrop]; exact List.mem_cons_self)
            rw [← ht] at hd
            exact hd.of_ne (by rw [hr]; exact running_ne_passed)
          subst hp
          obtain ⟨r', hK', hT'⟩ := hMove b _ c e w t r hK hti hNb hI hcur (by rw [htid]; exact hmemn)
            (by rw [hix]; exact ht.symm) hr hw hok (by rw [hix]; exact hfresh)
          refine ⟨_, rfl, r', hK', fun i hi => ?_,
            frame_next _ _ ((moveOn_frame b _ c e w hti hNb).1.acceptedMove (Nat.le_refl _) _ t) hbid⟩
          rcases hT' i hi with hc | hc
          · exact hkeep_touch r hT i hc
          · exact ⟨moved.getD n default, by rw [htake_succ]; exact List.mem_append_right _ (List.mem_singleton_self _),
              hfound, by rw [hc, hix]⟩

/-- **The re-settle keeps every property a rejoin keeps at an index of the list, and a move keeps of a running task
waiting for its attestation at a step**: `resettleMoved_ref` with no reference. -/
theorem resettleMoved_induct (K : Stepping → Prop) {moved : List String} (st : Stepping)
    (hRej : ∀ b ti, K b → ti < b.s.tasks.length → (b.s.tasks.getD ti default).id ∈ moved →
      K (rejoinAttester b ti))
    (hMove : ∀ (b : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (t : Task),
      K b → ti < b.s.tasks.length → (b.s.tasks.map (·.id)).Nodup → b.s.tasks.getD ti default = t →
      t.id ∈ moved → st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default = t →
      t.state = TaskRunning → t.wait = WaitAttestation → (stepAt t t.«at»).2 = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length (moveOn b ti c n w)))
    (hN : (st.s.tasks.map (·.id)).Nodup) (hM : moved.Nodup) (h : K st) :
    K (resettleMoved st.s moved st) :=
  (resettleMoved_ref (fun (_ : Unit) b => K b) st (fun _ _ => False)
    (fun b ti _ hK hlt _ hmem _ => ⟨(), hRej b ti hK hlt hmem, fun _ hc => absurd hc (by simp)⟩)
    (fun b ti c n w t _ hK hlt hNb hI hcur hmem hset hr hw hok _ =>
      ⟨(), hMove b ti c n w t hK hlt hNb hcur hmem (by
        have hx : (taskIndex b.s.tasks t.id).1 = ti := by
          have hq := taskIndex_nodup hNb hlt
          rw [hcur] at hq
          rw [hq]
        rw [← C5Frames.taskIndex_ids hI t.id, hx]
        exact hset) hr hw hok,
        fun _ hc => absurd hc (by simp)⟩)
    hN hM () h (fun _ hc => hc)).choose_spec

/-- The re-settle keeps every property a rejoin and a move keep at any index, from any stepping. -/
theorem resettleMoved_of (K : Stepping → Prop) (hRej : ∀ st ti, K st → K (rejoinAttester st ti))
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
      K st → K (acceptedMove p t k (moveOn st ti c n w)))
    (settled : State) (moved : List String) (st : Stepping) (h : K st) : K (resettleMoved settled moved st) := by
  unfold resettleMoved
  dsimp only [Id.run, pure, bind]
  refine forIn_pos_of moved st _ (fun _ b => K b) K h ?_ (fun _ hb => hb)
  intro n _ b hb
  try dsimp only
  generalize taskOf settled.tasks (moved.getD n default) = q
  obtain ⟨t, ok⟩ := q
  cases ok
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact ⟨_, rfl, hb⟩
  · simp only [↓reduceIte]
    rcases settleAttestationOf_cases settled t b with he | he | ⟨-, -, -, p, c, e, w, -, he⟩ <;> rw [he]
    · exact ⟨_, rfl, hb⟩
    · exact ⟨_, rfl, hRej _ _ hb⟩
    · exact ⟨_, rfl, hMove _ _ c e w p t _ hb⟩

/-- Where the tree lingers or a hold on the acceptance holds it, the pass changes nothing. -/
theorem settleSignOffs_idle (st : Stepping) (h : (st.s.lingers || signOffHeld st.s) = true) :
    settleSignOffs st = st := by
  have hl : signOffLoop st = st := by
    unfold signOffLoop signOffWalk
    simp [h]
  have hm : signOffMoved st = [] := by
    unfold signOffMoved signOffWalk
    simp [h]
  unfold settleSignOffs
  rw [hl, hm]
  simp

/-- **The sign-off pass's loop keeps every property its moves keep**: the move on of a task signed off at its
acceptance, then the mark of the accepted place. -/
theorem signOffLoop_of (K : Stepping → Prop)
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
      K st → K (acceptedMove p t k (moveOn st ti c n w)))
    (st : Stepping) (h : K st) : K (signOffLoop st) := by
  unfold signOffLoop signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun _ (r : Stepping × List String) => K r.1) (fun r => K r.1) h ?_ (fun _ hb => hb)
  intro n _ r hr
  try dsimp only
  split
  · exact ⟨_, rfl, hr⟩
  · exact ⟨_, rfl, hMove _ _ _ _ _ _ _ _ hr⟩

/-- **The sign-off pass's loop keeps every property its own move keeps**, with the guard the loop read: the task
stands signed off where the loop moves it, and the move is the loop's own — the accepted step's report, no notice and
the acceptance's run ended, then the mark of the accepted place. -/
theorem signOffLoop_guarded (K : Stepping → Prop)
    (hMove : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → b.s.tasks.getD ti default = t →
      signedOff b.s t = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (h : K st) : K (signOffLoop st) := by
  unfold signOffLoop signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun _ (r : Stepping × List String) => K r.1) (fun r => K r.1) h ?_ (fun _ hb => hb)
  intro n _ r hK
  try dsimp only
  split
  · exact ⟨_, rfl, hK⟩
  · rename_i hsigned
    exact ⟨_, rfl, hMove _ _ _ hK rfl (by simpa using hsigned)⟩

/-- **The sign-off pass's loop keeps every property its own move keeps**: `signOffLoop_guarded` where the guard the
loop read is not needed. -/
theorem signOffLoop_concrete (K : Stepping → Prop)
    (hMove : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → b.s.tasks.getD ti default = t →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (h : K st) : K (signOffLoop st) :=
  signOffLoop_guarded K (fun b ti t hb hcur _ => hMove b ti t hb hcur) st h

/-- **The sign-off pass's loop keeps every property its moves keep**, with what the loop knows of each move: the task
stands at an index of the list, the ids are distinct, the task is signed off there, and the move is the loop's own —
the accepted step's report, no notice, and the acceptance's run ended. -/
theorem signOffLoop_signed (K : Stepping → Prop)
    (hMove : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → ti < b.s.tasks.length →
      (b.s.tasks.map (·.id)).Nodup → b.s.tasks.getD ti default = t → signedOff b.s t = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (signOffLoop st) := by
  unfold signOffLoop signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun _ (r : Stepping × List String) => K r.1 ∧ r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id))
    (fun r => K r.1) ⟨h, rfl⟩ ?_ (fun _ hb => hb.1)
  intro n hn r ⟨hK, hI⟩
  have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD n default = n := by
    rw [getD_range' hn]
    simp
  rw [hel]
  have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
  have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
  try dsimp only
  split
  · exact ⟨_, rfl, hK, hI⟩
  · rename_i hsigned
    have hs : signedOff r.1.s (r.1.s.tasks.getD n default) = true := by simpa using hsigned
    refine ⟨_, rfl, hMove _ _ _ hK hlt hNr rfl hs, ?_⟩
    show (acceptedMove _ _ _ (moveOn r.1 n _ _ _)).s.tasks.map (·.id) = st.s.tasks.map (·.id)
    rw [acceptedMove_s]
    exact ((moveOn_frame r.1 n _ _ _ hlt hNr).1.1.2.2.1).trans hI

/-- The sign-off pass's loop keeps every task's id, where the ids are distinct. -/
theorem signOffLoop_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (signOffLoop st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold signOffLoop signOffWalk
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of _ ((st, []) : Stepping × List String) _
    (fun _ (r : Stepping × List String) => r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id))
    (fun r => r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id)) rfl ?_ (fun _ h => h)
  intro n hn r hI
  have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD n default = n := by
    rw [getD_range' hn]
    simp
  rw [hel]
  have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
  have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
  try dsimp only
  split
  · exact ⟨_, rfl, hI⟩
  · refine ⟨_, rfl, ?_⟩
    show (acceptedMove _ _ _ (moveOn r.1 n _ _ _)).s.tasks.map (·.id) = st.s.tasks.map (·.id)
    rw [acceptedMove_s]
    exact ((moveOn_frame r.1 n _ _ _ hlt hNr).1.1.2.2.1).trans hI

/-- The sign-off pass keeps every property its loop keeps and every re-settle of the loop's output keeps. -/
theorem settleSignOffs_of (K : Stepping → Prop) (st : Stepping) (hLoop : K (signOffLoop st))
    (hRes : (signOffLoop st).s.attests = true → ∀ moved, K (resettleMoved (signOffLoop st).s moved (signOffLoop st))) :
    K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only
  split
  · exact hLoop
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
    exact hRes (by simpa using hc.1) _

/-- **The sign-off pass keeps every property its loop keeps and the re-settle keeps**: the pass is the loop, then, on a
plan that attests where the loop moved a task, the re-settle of the moved ids, which are distinct, on the state the loop
left, whose tasks' ids are distinct. -/
theorem settleSignOffs_induct (K : Stepping → Prop) (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hLoop : K (signOffLoop st))
    (hRes : (signOffLoop st).s.attests = true → ((signOffLoop st).s.tasks.map (·.id)).Nodup →
      (signOffMoved st).Nodup → K (resettleMoved (signOffLoop st).s (signOffMoved st) (signOffLoop st))) :
    K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only
  split
  · exact hLoop
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
    exact hRes (by simpa using hc.1) (by rw [signOffLoop_ids st hN]; exact hN) (signOffMoved_nodup st hN)

/--
info: 'Workflow.SignOffResettle.settleAttestationOf_cases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleAttestationOf_cases
/--
info: 'Workflow.SignOffResettle.signOffMoved_nodup' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffMoved_nodup
/--
info: 'Workflow.SignOffResettle.signOffLoop_ids' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_ids
/--
info: 'Workflow.SignOffResettle.resettleMoved_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resettleMoved_induct
/--
info: 'Workflow.SignOffResettle.settleSignOffs_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_induct
/--
info: 'Workflow.SignOffResettle.resettleMoved_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resettleMoved_of
/--
info: 'Workflow.SignOffResettle.settleSignOffs_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_of
/--
info: 'Workflow.SignOffResettle.resettleMoved_ref' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resettleMoved_ref
/--
info: 'Workflow.SignOffResettle.signOffLoop_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_of
/--
info: 'Workflow.SignOffResettle.signOffLoop_signed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_signed
/--
info: 'Workflow.SignOffResettle.signOffLoop_concrete' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_concrete
/--
info: 'Workflow.SignOffResettle.settleSignOffs_idle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_idle

end Workflow.SignOffResettle
