import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressEntryAttest

/-!
# The settle of the attestations keeps the invariant within a fact

`settleAttestations` repeats `settlePass` until a pass changes nothing, with a bound of one more
pass than there are tasks. Each pass runs `finishAttested`, then settles each task it left.
The pass may move a task on, rejoin it (carried before its first join), or hold it while a task
verifies. For a stale join on the same snapshot with no verifier, it can instead queue a read
or tell the architect why the blocked join stalled. These reads and notices change no task.

`pass_keeps_of` proves preservation for one pass; `settle_keeps_of` lifts it over the repeated
passes, which keep task ids. `settleAttestations_keeps` applies this to `ProgressEntry.Keeps`.
-/

namespace Workflow.ProgressReport

open Workflow SettleFrame

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true] at h
  exact ⟨h.1.1.1, h.1.1.2, by simpa using h.2⟩

/-! ## What the settle does in place of a rejoin: a queued read, or a notice of a blocked join -/

/-- The read the settle queues in place of a rejoin (`queueAttestationReadAtRun`) moves no task: its
stepping is the input, or the input with the read emitted. -/
theorem pass_same_atRun (st : Stepping) (s : State) (T : Task) :
    SettleFrame.Same st (queueAttestationReadAtRun st s T).1 := by
  unfold queueAttestationReadAtRun
  dsimp only
  repeat' split
  all_goals first
    | exact SettleFrame.Same.refl _
    | exact SettleFrame.same_emit _ _

/-- The notice of a stall at the merge's gate (`tellGateStalled`) moves no task: it writes a told
record and emits the notice, or changes nothing where that record stands (`SettleFrame.same_tellGateStalled`). -/
theorem pass_same_tellGate (st : Stepping) (T : Task) : SettleFrame.Same st (tellGateStalled st T) :=
  SettleFrame.same_tellGateStalled st T

/-- The notice of the work a blocked join lacks (`tellGateWorkStalled`) moves no task: it writes a
told record and emits the notice, or changes nothing where that record stands
(`SettleFrame.same_tellGateWorkStalled`). -/
theorem pass_same_tellWork (st : Stepping) (T : Task) : SettleFrame.Same st (tellGateWorkStalled st T) :=
  SettleFrame.same_tellGateWorkStalled st T

/-- The read the settle queues keeps every field the invariant reads and only adds effects. -/
theorem pass_fr_atRun (st : Stepping) (s : State) (T : Task) :
    ProgressEntry.Fr st (queueAttestationReadAtRun st s T).1 := by
  unfold queueAttestationReadAtRun
  dsimp only
  repeat' split
  all_goals first
    | exact ProgressEntry.Fr.refl _
    | exact ProgressEntry.fr_emit _ _

/-- The tell of a stall at the merge's gate (`tellGateNotice`), whichever notice it is handed, keeps every field the
invariant reads and only adds effects. -/
theorem pass_fr_tellGateNotice (st : Stepping) (T : Task) (n : Notice) :
    ProgressEntry.Fr st (tellGateNotice st T n) := by
  unfold Workflow.tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · exact ProgressEntry.Fr.refl _
  · exact (ProgressEntry.fr_told _ _).trans (ProgressEntry.fr_emit _ _)

/-- The notice of a stall at the merge's gate keeps every field the invariant reads and only adds effects. -/
theorem pass_fr_tellGate (st : Stepping) (T : Task) : ProgressEntry.Fr st (tellGateStalled st T) :=
  pass_fr_tellGateNotice st T (gateStalledNotice st.s T)

/-- The notice of the work a blocked join lacks keeps every field the invariant reads and only adds effects. -/
theorem pass_fr_tellWork (st : Stepping) (T : Task) : ProgressEntry.Fr st (tellGateWorkStalled st T) :=
  pass_fr_tellGateNotice st T (gateWorkStalledNotice st.s T)

set_option backward.split false in
/-- One settle pass keeps every property its moves, reads and notices keep. -/
theorem pass_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hQueue : ∀ (st : Stepping) (s : State) (t : Task), K st → K (queueAttestationReadAtRun st s t).1)
    (hGate : ∀ (st : Stepping) (t : Task), K st → K (tellGateStalled st t))
    (hWork : ∀ (st : Stepping) (t : Task), K st → K (tellGateWorkStalled st t))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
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
      | with_reducible exact ⟨hx.same_step (pass_same_atRun _ _ _), hQueue x _ _ hK⟩
      | with_reducible exact ⟨hx.same_step (pass_same_tellGate _ _), hGate x _ hK⟩
      | with_reducible exact ⟨hx.same_step (pass_same_tellWork _ _), hWork x _ hK⟩
      | exact ⟨move_step hx hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)⟩

set_option backward.split false in
/-- One settle pass keeps every property its actions keep, without index or task contracts. -/
theorem pass_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → K (rejoinAttester st ti c))
    (hQueue : ∀ (st : Stepping) (s : State) (t : Task), K st → K (queueAttestationReadAtRun st s t).1)
    (hGate : ∀ (st : Stepping) (t : Task), K st → K (tellGateStalled st t))
    (hWork : ∀ (st : Stepping) (t : Task), K st → K (tellGateWorkStalled st t))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_inv' K _ ?_ _ _ (hFin st h)
    intro _ b hb
    repeat' split
    all_goals refine ⟨_, Or.inl rfl, ?_⟩
    all_goals first
      | with_reducible exact hQueue _ _ _ hb
      | with_reducible exact hGate _ _ hb
      | with_reducible exact hWork _ _ hb
      | exact hb
      | exact hRej _ _ _ hb
      | exact hMove _ _ _ _ _ hb

/-- **The settle of the attestations keeps every property of a stepping that its moves keep**: each pass keeps it and
the task ids (`SettleFrame.settled_pass`). -/
theorem settle_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hQueue : ∀ (st : Stepping) (s : State) (t : Task), K st → K (queueAttestationReadAtRun st s t).1)
    (hGate : ∀ (st : Stepping) (t : Task), K st → K (tellGateStalled st t))
    (hWork : ∀ (st : Stepping) (t : Task), K st → K (tellGateWorkStalled st t))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settleAttestations st) :=
  (SettleRepeat.settle_inv (fun x => (x.s.tasks.map (·.id)).Nodup ∧ K x)
    (fun x hx => ⟨by rw [(settled_pass x hx.1).2.2.1]; exact hx.1,
      pass_keeps_of K hFin hRej hQueue hGate hWork hMove x hx.1 hx.2⟩)
    st ⟨hN, h⟩).2

/-- The repeated settle keeps every property all actions of a pass keep. -/
theorem settle_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → K (rejoinAttester st ti c))
    (hQueue : ∀ (st : Stepping) (s : State) (t : Task), K st → K (queueAttestationReadAtRun st s t).1)
    (hGate : ∀ (st : Stepping) (t : Task), K st → K (tellGateStalled st t))
    (hWork : ∀ (st : Stepping) (t : Task), K st → K (tellGateWorkStalled st t))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settleAttestations st) :=
  SettleRepeat.settle_inv K (pass_preserves K hFin hRej hQueue hGate hWork hMove) st h

/-- The distinct task ids of a state that keeps the invariant (`Rows.Contract`). -/
theorem invAt_nodup {P : List (String × Int64)} {s : State} (h : Progress.InvAt P s) :
    (s.tasks.map (·.id)).Nodup := by
  obtain ⟨⟨⟨hN, -⟩, -⟩, -⟩ := h
  exact hN

/-- **The settle of the attestations keeps the invariant within a fact**, from what `finishAttested`,
`rejoinAttester` and `moveOn` keep of it and of the effects (`ProgressEntry.Keeps`, `ProgressEntry.Grows`); the read it
queues and the notices of a blocked join keep every field the invariant reads and only add effects (`pass_fr_atRun`,
`pass_fr_tellGate`, `pass_fr_tellWork`). -/
theorem settleAttestations_keeps_of {P : List (String × Int64)}
    (hFin : ∀ st, ProgressEntry.Keeps P st → ProgressEntry.Keeps P (finishAttested st))
    (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRej : ∀ st ti c, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      ProgressEntry.Keeps P (rejoinAttester st ti c))
    (hRejG : ∀ st ti c, ProgressEntry.Grows st (rejoinAttester st ti c))
    (hMove : ∀ st ti c n w, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ProgressEntry.Keeps P (moveOn st ti c n w))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w))
    (st : Stepping) (h : ProgressEntry.Keeps P st) : ProgressEntry.Keeps P (settleAttestations st) := by
  rcases h with hb | hi
  · exact Or.inl (settle_preserves ProgressEntry.Bad (fun x hx => hx.grows (hFinG x))
      (fun x ti c hx => hx.grows (hRejG x ti c)) (fun x s t hx => hx.grows (pass_fr_atRun x s t).2)
      (fun x t hx => hx.grows (pass_fr_tellGate x t).2) (fun x t hx => hx.grows (pass_fr_tellWork x t).2)
      (fun x ti c n w hx => hx.grows (hMoveG x ti c n w)) st hb)
  · exact settle_keeps_of (ProgressEntry.Keeps P) hFin hRej (fun x s t hx => hx.fr (pass_fr_atRun x s t))
      (fun x t hx => hx.fr (pass_fr_tellGate x t)) (fun x t hx => hx.fr (pass_fr_tellWork x t)) hMove st
      (invAt_nodup hi) (Or.inr hi)

/-- The settle of the attestations only adds effects, keeping their ids, from what its moves do; the read it queues and
the notices of a blocked join emit that read or notice, or nothing (`pass_fr_atRun`, `pass_fr_tellGate`,
`pass_fr_tellWork`). -/
theorem settleAttestations_grows_of (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRejG : ∀ st ti c, ProgressEntry.Grows st (rejoinAttester st ti c))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w)) (st : Stepping) :
    ProgressEntry.Grows st (settleAttestations st) :=
  settle_preserves (ProgressEntry.Grows st) (fun x hx => hx.trans (hFinG x))
    (fun x ti c hx => hx.trans (hRejG x ti c))
    (fun x s t hx => hx.trans (pass_fr_atRun x s t).2) (fun x t hx => hx.trans (pass_fr_tellGate x t).2)
    (fun x t hx => hx.trans (pass_fr_tellWork x t).2)
    (fun x ti c n w hx => hx.trans (hMoveG x ti c n w)) st (ProgressEntry.Grows.refl st)

/-- **The settle of the attestations keeps the invariant within a fact.** -/
theorem settleAttestations_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleAttestations st) :=
  settleAttestations_keeps_of (fun _ h => ProgressEntry.finishAttested_keeps h) ProgressEntry.grows_finishAttested
    (fun _ ti _ h _ => ProgressEntry.rejoinAttester_keeps h ti) ProgressEntry.grows_rejoinAttester
    (fun _ _ c n w h hi _ hr _ hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    ProgressEntry.grows_moveOn st h

/-- The settle of the attestations only adds effects, keeping their ids. -/
theorem settleAttestations_grows (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  settleAttestations_grows_of ProgressEntry.grows_finishAttested ProgressEntry.grows_rejoinAttester
    ProgressEntry.grows_moveOn st


/-- info: 'Workflow.ProgressReport.pass_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_keeps_of
/-- info: 'Workflow.ProgressReport.pass_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_preserves
/-- info: 'Workflow.ProgressReport.settle_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps_of
/-- info: 'Workflow.ProgressReport.settle_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_preserves
/-- info: 'Workflow.ProgressReport.settleAttestations_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps_of
/-- info: 'Workflow.ProgressReport.settleAttestations_grows_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_grows_of

/-- info: 'Workflow.ProgressReport.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps

end Workflow.ProgressReport
