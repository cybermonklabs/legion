import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5Reach
import Cores.Workflow.WaitsFrame

/-!
# The owner's sign-off pass, and the pass run to rest (INFRA-6532 S4)

Go's `settleSignOffs` (`core/workflow/settle.go`, 812d36f2) is the owner's sign-off pass: one loop over the tasks that
moves each task signed off at its acceptance, and answers whether it moved one. Go's `settleSignOffsToRest` runs the
pass, and while it moves a task on a plan that attests, the whole attestation settle and the pass again. The copy's
`settleSignOffs` (Step.lean) is that pass, `signOffLoop` the stepping it leaves, `signOffRounds` the loop of rounds for
at most a number of rounds, and `settleSignOffsToRest` that loop bounded by the steps of all the lines plus one, which
`SignOffRestEnds.rested` proves is enough.

Every proof that a property survives the pass, or the pass run to rest, reads it here, once:

- `signOffLoop_of`, `signOffLoop_guarded`, `signOffLoop_concrete`, `signOffLoop_signed`: a property each move of the
  pass keeps survives the pass, read with what the loop knows of each move.
- `settleSignOffs_none`, `settleSignOffs_idle`: where no task stands signed off, or a hold or the tree's linger holds,
  the pass changes nothing and moves no task.
- `settleAttestations_of`: a property `finishAttested`, a rejoin, a move of a task that runs and waits for its
  attestation at a step, and the mark of the accepted place keep survives the attestation settle.
- `moveOn_waits_at`: a move leaves its task waiting for its attestation only at the place it stood at.
- `settleSignOffsToRest_induct`: a property the pass keeps, and the attestation settle keeps after a pass that moved a
  task on a plan that attests, survives the pass run to rest.
-/

namespace Workflow.SignOffRest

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

/-- Where no task of the stepping stands signed off, the pass moves nothing: each task the loop reads is the one it
started with (the loop writes only the task it moves), and none is signed off. -/
theorem settleSignOffs_none (st : Stepping)
    (hn : ∀ k, k < st.s.tasks.length → signedOff st.s (st.s.tasks.getD k default) = false) :
    settleSignOffs st = (st, false) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
    [0:st.s.tasks.length].step) ((st, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => r = (st, false))
    (fun r => r = (st, false)) rfl ?_ (fun _ hb => hb)
  intro n hn' r hI
  have hn'' : n < st.s.tasks.length := by rw [← hr]; exact hn'
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD n default = n := by
    rw [getD_range' hn']
    simp
  rw [hel]
  try dsimp only
  subst hI
  simp only [hn n hn'', Bool.not_false, ↓reduceIte]
  exact ⟨_, rfl, rfl⟩

/-- Where the tree lingers or a hold on the acceptance holds it, the pass changes nothing and moves no task. -/
theorem settleSignOffs_idle (st : Stepping) (h : (st.s.lingers || signOffHeld st.s) = true) :
    settleSignOffs st = (st, false) := by
  unfold settleSignOffs
  simp [h]

/-- **The sign-off pass's loop keeps every property its moves keep**: the move on of a task signed off at its
acceptance, then the mark of the accepted place. -/
theorem signOffLoop_of (K : Stepping → Prop)
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
      K st → K (acceptedMove p t k (moveOn st ti c n w)))
    (st : Stepping) (h : K st) : K (signOffLoop st) := by
  unfold signOffLoop settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => K r.1) (fun r => K r.1) h ?_ (fun _ hb => hb)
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
  unfold signOffLoop settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => K r.1) (fun r => K r.1) h ?_ (fun _ hb => hb)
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
  unfold signOffLoop settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => K r.1 ∧ r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id))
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
  unfold signOffLoop settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine forIn_pos_of _ ((st, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id))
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

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true] at h
  exact ⟨h.1.1.1, h.1.1.2, by simpa using h.2⟩

/-- **The settle of the attestations keeps every property of a stepping that its moves keep.** -/
theorem settleAttestations_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settleAttestations st) := by
  unfold settleAttestations
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ K (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩, hFin st h⟩
      rcases hd j with h | ⟨-, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ K x) _ _ _ h0 ?_).2
    intro n hn x ⟨hx, hK⟩
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hS := hW.2
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, rejoin_step hx, hRej x n hK hxl⟩
    split
    · exact ⟨_, rfl, hx.skip, hK⟩
    rename_i hB
    obtain ⟨hr, hw, hok⟩ := move_guard hB
    have hT : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default :=
      (hx.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.skip, hK⟩
      | with_reducible exact ⟨rejoin_step hx, hRej x n hK hxl⟩
      | exact ⟨(move_step hx hS hxl hxN hr hw _ _ _ (moveEnding_task _ _ _ _ _)).acceptedMove hx.len _ _,
          hAcc _ _ _ _ (hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw)
            (by rw [hT]; exact hok))⟩


/-- A move on leaves its task running and waiting for its attestation only at the place it stood at: only where the
merge's gate held it (`WaitsFrame.moveOn_wait`), and a gate that holds keeps the place. -/
theorem moveOn_waits_at {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hrun : ((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning)
    (hw : ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation) :
    ((moveOn x j c n w).s.tasks.getD j default).«at» = (x.s.tasks.getD j default).«at» :=
  (moveOn_held_at (WaitsFrame.moveOn_wait hj hN hrun hw)).trans (C5Reach.passAttested_at x j hj)

/-- The pass moves no task that runs waiting for its join: it moves only a task signed off, which waits for nothing,
and a move writes only its own task but for tasks it makes done from passed. -/
theorem signOffLoop_joinWaits (P : Nat → Prop) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : ∀ i, P i → (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin) :
    ∀ i, P i → ((signOffLoop x).s.tasks.getD i default).state = TaskRunning ∧
      ((signOffLoop x).s.tasks.getD i default).wait = WaitJoin :=
  signOffLoop_signed (fun b => ∀ i, P i → (b.s.tasks.getD i default).state = TaskRunning ∧
      (b.s.tasks.getD i default).wait = WaitJoin)
    (fun b ti t hb hlt hNb hcur hs i hi => by
      have hwt : t.wait = "" := by
        unfold signedOff at hs
        generalize stepAt t t.«at» = q at hs
        obtain ⟨step, ok⟩ := q
        simp only [Bool.and_eq_true, beq_iff_eq] at hs
        exact hs.1.1.2
      have hik : i ≠ ti := by
        rintro rfl
        have h2 := (hb i hi).2
        rw [hcur, hwt] at h2
        exact absurd h2 (by decide)
      rw [acceptedMove_s]
      rw [((moveOn_frame b ti _ _ _ hlt hNb).1.2 i hik).of_ne
        (by rw [(hb i hi).1]; exact running_ne_passed)]
      exact hb i hi)
    x hN hw

/-- **The pass run to rest keeps every property the pass keeps and the attestation settle keeps**: each round is the
pass, then, where it moved a task on a plan that attests, the attestation settle. -/
theorem signOffRounds_induct (K : Stepping → Prop) (hLoop : ∀ y, K y → K (signOffLoop y))
    (hSettle : ∀ x, K x → K (signOffLoop x) → (settleSignOffs x).2 = true → (signOffLoop x).s.attests = true →
      K (settleAttestations (signOffLoop x))) :
    ∀ (fuel : Nat) (st : Stepping), K st → K (signOffRounds fuel st)
  | 0, _, h => h
  | fuel + 1, st, h => by
    unfold signOffRounds
    have hL : K (settleSignOffs st).1 := hLoop st h
    generalize hr : settleSignOffs st = r at hL
    obtain ⟨out, moved⟩ := r
    dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true] at hc
      have hs := hSettle st h (hLoop st h) (by rw [hr]; exact hc.1) (by unfold signOffLoop; rw [hr]; exact hc.2)
      unfold signOffLoop at hs
      rw [hr] at hs
      exact signOffRounds_induct K hLoop hSettle fuel _ hs
    · exact hL

/-- **The pass run to rest keeps every property the pass keeps and the attestation settle keeps** (Go's
`settleSignOffsToRest`). -/
theorem settleSignOffsToRest_induct (K : Stepping → Prop) (hLoop : ∀ y, K y → K (signOffLoop y))
    (hSettle : ∀ x, K x → K (signOffLoop x) → (settleSignOffs x).2 = true → (signOffLoop x).s.attests = true →
      K (settleAttestations (signOffLoop x)))
    (st : Stepping) (h : K st) : K (settleSignOffsToRest st) :=
  signOffRounds_induct K hLoop hSettle _ st h

/--
info: 'Workflow.SignOffRest.settleSignOffs_none' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_none
/--
info: 'Workflow.SignOffRest.settleSignOffs_idle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_idle
/--
info: 'Workflow.SignOffRest.signOffLoop_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_of
/--
info: 'Workflow.SignOffRest.signOffLoop_guarded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_guarded
/--
info: 'Workflow.SignOffRest.signOffLoop_concrete' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_concrete
/--
info: 'Workflow.SignOffRest.signOffLoop_signed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_signed
/--
info: 'Workflow.SignOffRest.signOffLoop_ids' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_ids
/--
info: 'Workflow.SignOffRest.signOffRounds_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffRounds_induct
/--
info: 'Workflow.SignOffRest.settleSignOffsToRest_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffsToRest_induct
/--
info: 'Workflow.SignOffRest.settleAttestations_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleAttestations_of
/--
info: 'Workflow.SignOffRest.moveOn_waits_at' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moveOn_waits_at
/--
info: 'Workflow.SignOffRest.signOffLoop_joinWaits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_joinWaits

end Workflow.SignOffRest
