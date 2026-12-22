import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5Reach
import Cores.Workflow.WaitsFrame
import Cores.Workflow.SettleRepeat

/-!
# The owner's sign-off pass, and the settle's rounds over it (INFRA-6532 S4)

Go's `settleSignOffs` (`core/workflow/settle.go`) is the owner's sign-off pass: one loop over the tasks that moves each
task signed off at its acceptance. Each round of Go's `settleAttestations` (`core/workflow/attest.go`) is this pass,
then the pass of the attestation settle (`attestRound`, `Step.lean`), until a round changes nothing.

Every proof that a property survives the sign-off pass, the attestation pass or the settle reads it here, once:

- `settleSignOffs_of`, `settleSignOffs_guarded`, `settleSignOffs_concrete`: a property each move of the sign-off pass
  keeps survives the pass, read with what the loop knows of each move (`settleSignOffs_signed`, with the ids and the
  index, and `settleSignOffs_none`, `settleSignOffs_idle`, `settleSignOffs_ids` are in `ProofsSettle.lean`, which
  the frame of the settle, `SettleFrame.settled_settle`, reads).
- `settlePass_of`: a property `finishAttested`, a rejoin, a move of a task that runs and waits for its attestation at a
  step, and the mark of the accepted place keep survives one pass of the attestation settle.
- `settleAttestations_of`: a property those moves and the sign-off pass's own moves keep survives the settle, every
  round of it.
- `moveOn_waits_at`: a move leaves its task waiting for its attestation only at the place it stood at.
-/

namespace Workflow.SignOffRest

open SettleFrame

private theorem passAttested_default_of_oob (st : Stepping) (j : Nat) (hj : st.s.tasks.length ≤ j) :
    (passAttested st j).2.s.tasks.getD j default = (default : Task) ∧
      st.s.tasks.getD j default = (default : Task) := by
  have hj' : (passAttested st j).2.s.tasks.length ≤ j := by
    rw [(passAttested_frame st j).1.1.length]
    exact hj
  exact ⟨by simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none hj', Option.getD_none],
    by simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none hj, Option.getD_none]⟩

/-- A move the gate holds writes the task's wait and heads alone: it keeps its place. -/
theorem moveOn_held_at {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hp : (passAttested x j).1 = true) :
    ((moveOn x j c n w).s.tasks.getD j default).«at» = ((passAttested x j).2.s.tasks.getD j default).«at» := by
  by_cases hg : x.group = none
  case neg =>
    cases ht : x.group with
    | none => exact (hg ht).elim
    | some g =>
      rw [moveOn_group _ _ _ _ _ ht]
      by_cases hj : j < x.s.tasks.length
      · exact (C5Reach.passAttested_at x j hj).symm
      · obtain ⟨h1, h2⟩ := passAttested_default_of_oob x j (Nat.le_of_not_lt hj)
        change (x.s.tasks.getD j default).«at» = _
        rw [h1, h2]
  unfold moveOn
  simp only [hg, Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp ⊢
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
  by_cases hg : x.group = none
  case neg =>
    cases ht : x.group with
    | none => exact (hg ht).elim
    | some g =>
      rw [moveOn_group _ _ _ _ _ ht]
      by_cases hj : j < x.s.tasks.length
      · exact (C5Reach.passAttested_line x j hj).symm
      · obtain ⟨h1, h2⟩ := passAttested_default_of_oob x j (Nat.le_of_not_lt hj)
        change (x.s.tasks.getD j default).line = _
        rw [h1, h2]
  unfold moveOn
  simp only [hg, Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp ⊢
  obtain ⟨held, st1⟩ := q
  dsimp only at hp ⊢
  subst hp
  simp only [↓reduceIte]
  split
  · rw [emit_eq]
  · rfl

/-- **The sign-off pass keeps every property its moves keep**: the move on of a task signed off at its acceptance,
then the mark of the accepted place. -/
theorem settleSignOffs_of (K : Stepping → Prop)
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
      K st → K (acceptedMove p t k (moveOn st ti c n w)))
    (st : Stepping) (h : K st) : K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) st _ (fun _ (r : Stepping) => K r) (fun r => K r) h ?_ (fun _ hb => hb)
  intro n _ r hr
  try dsimp only
  split
  · exact ⟨_, rfl, hr⟩
  · exact ⟨_, rfl, hMove _ _ _ _ _ _ _ _ hr⟩

/-- **The sign-off pass keeps every property its own move keeps**, with the guard the loop read: the task stands
signed off where the loop moves it, and the move is the loop's own — the accepted step's report, no notice and the
acceptance's run ended, then the mark of the accepted place. -/
theorem settleSignOffs_guarded (K : Stepping → Prop)
    (hMove : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → b.s.tasks.getD ti default = t →
      signedOff b.s t = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (h : K st) : K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) st _ (fun _ (r : Stepping) => K r) (fun r => K r) h ?_ (fun _ hb => hb)
  intro n _ r hK
  try dsimp only
  split
  · exact ⟨_, rfl, hK⟩
  · rename_i hsigned
    exact ⟨_, rfl, hMove _ _ _ hK rfl (by simpa using hsigned)⟩

/-- **The sign-off pass keeps every property its own move keeps**: `settleSignOffs_guarded` where the guard the loop
read is not needed. -/
theorem settleSignOffs_concrete (K : Stepping → Prop)
    (hMove : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → b.s.tasks.getD ti default = t →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (h : K st) : K (settleSignOffs st) :=
  settleSignOffs_guarded K (fun b ti t hb hcur _ => hMove b ti t hb hcur) st h

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true] at h
  exact ⟨h.1.1.1, h.1.1.2, by simpa using h.2⟩

/-- **One pass of the attestation settle keeps every property of a stepping that its moves keep.** -/
theorem settlePass_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ K (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩, hFin st h⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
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
    · exact ⟨_, rfl, rejoin_step hx (fun _ _ _ _ => hS n), hRej x n _ hK hxl⟩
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
      | with_reducible exact ⟨rejoin_step hx (fun _ _ _ _ => hS n), hRej x n _ hK hxl⟩
      | exact ⟨(move_step hx hS hxl hxN hr hw _ _ _ (moveEnding_task _ _ _ _ _)).acceptedMove hx.len _ _,
          hAcc _ _ _ _ (hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw)
            (by rw [hT]; exact hok))⟩

/-- One round (`attestRound`: the sign-off pass, then the pass) keeps every task's id, where the ids are distinct. -/
theorem attestRound_ids (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) :
    (attestRound x).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  have hS : (settleSignOffs x).s.tasks.map (·.id) = x.s.tasks.map (·.id) := settleSignOffs_ids x hN
  rw [SettleRepeat.attestRound_eq, (settled_pass _ (by rw [hS]; exact hN)).2.2.1, hS]

/-- **The settle of the attestations keeps every property of a stepping that its moves keep**: each round is the
sign-off pass (`settleSignOffs_signed`), then the pass (`settlePass_of`), and keeps the task ids. -/
theorem settleAttestations_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (hSign : ∀ (b : Stepping) (ti : Nat) (t : Task), K b → ti < b.s.tasks.length →
      (b.s.tasks.map (·.id)).Nodup → b.s.tasks.getD ti default = t → signedOff b.s t = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t b.effects.length
        (moveOn b ti (acceptedReport b.s t) default
          (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
            (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2)))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settleAttestations st) :=
  (SettleRepeat.settle_inv (fun x => (x.s.tasks.map (·.id)).Nodup ∧ K x)
    (fun x hx => by
      have hS : (settleSignOffs x).s.tasks.map (·.id) = x.s.tasks.map (·.id) := settleSignOffs_ids x hx.1
      have hSN : ((settleSignOffs x).s.tasks.map (·.id)).Nodup := by rw [hS]; exact hx.1
      refine ⟨by rw [attestRound_ids x hx.1]; exact hx.1, ?_⟩
      rw [SettleRepeat.attestRound_eq]
      exact settlePass_of K hFin hRej hMove hAcc _ hSN (settleSignOffs_signed K hSign x hx.1 hx.2))
    st ⟨hN, h⟩).2

/-- A move on leaves its task running with an attestation wait at the same place. An ordinary move does so at a
held gate; under a member take it keeps the original task (`moveOn_group`). -/
theorem moveOn_waits_at {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hrun : ((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning)
    (hw : ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation) :
    ((moveOn x j c n w).s.tasks.getD j default).«at» = (x.s.tasks.getD j default).«at» := by
  cases hg : x.group with
  | none => exact (moveOn_held_at (WaitsFrame.moveOn_wait hj hN hg hrun hw)).trans (C5Reach.passAttested_at x j hj)
  | some g =>
    rw [moveOn_group _ _ _ _ _ hg]

/-- The pass moves no task that runs waiting for its join: it moves only a task signed off, which waits for nothing,
and a move writes only its own task but for tasks it makes done from passed. -/
theorem settleSignOffs_joinWaits (P : Nat → Prop) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : ∀ i, P i → (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin) :
    ∀ i, P i → ((settleSignOffs x).s.tasks.getD i default).state = TaskRunning ∧
      ((settleSignOffs x).s.tasks.getD i default).wait = WaitJoin :=
  settleSignOffs_signed (fun b => ∀ i, P i → (b.s.tasks.getD i default).state = TaskRunning ∧
      (b.s.tasks.getD i default).wait = WaitJoin)
    (fun b ti t hb hlt hNb hcur hs i hi => by
      have hwt : t.wait = "" := (atAcceptance_of_signedOff hs).2.1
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

/--
info: 'Workflow.SignOffRest.settleSignOffs_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_of
/--
info: 'Workflow.SignOffRest.settleSignOffs_guarded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_guarded
/--
info: 'Workflow.SignOffRest.settleSignOffs_concrete' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_concrete
/--
info: 'Workflow.SignOffRest.settlePass_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settlePass_of
/--
info: 'Workflow.SignOffRest.attestRound_ids' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestRound_ids
/--
info: 'Workflow.SignOffRest.settleAttestations_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleAttestations_of
/--
info: 'Workflow.SignOffRest.moveOn_waits_at' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moveOn_waits_at
/--
info: 'Workflow.SignOffRest.settleSignOffs_joinWaits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_joinWaits

end Workflow.SignOffRest
