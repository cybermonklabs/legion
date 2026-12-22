import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressEntryAttest

/-!
# The settle of the attestations keeps the invariant within a fact

`settleAttestations` (`Step.lean`) repeats its pass (`settlePass`) until a pass changes nothing, at most one pass more
than the tasks (`settleRounds`). The pass runs `finishAttested`, then passes over the tasks it left: it rejoins an
attester that implements nothing after a stale join, after its waiting work stands but was rejected, unreported or
no longer current, or before its first join with that join carried. The rejoin holds the task instead while a task
verifies. Otherwise the pass re-enters a review whose approval does not decide the current pull request head,
moves on a task that waits for its attestation (`moveOn`), or leaves it alone. Each move is of the task at the
pass's index, which it finds by id (`SettleFrame.settled_pass`). A task the pass moves on runs, waits for its
attestation and stands at a step, as the guard read it on the list `finishAttested` left: no earlier move of the
pass changed it but to make it done, which a running task is not made.

`pass_keeps_of` proves this of one pass for any property kept by the finish, rejoin, review re-entry and move-on;
`settle_keeps_of` lifts it over the passes (a pass keeps the ids, so distinct ids stay distinct);
`settleAttestations_keeps` instantiates it with the invariant within a fact (`ProgressEntry.Keeps`).
-/

namespace Workflow.ProgressReport

open Workflow SettleFrame

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true] at h
  exact ⟨h.1.1.1, h.1.1.2, by simpa using h.2⟩

/-- One pass of the settle (`settlePass`) keeps every property of a stepping that its moves keep. -/
theorem pass_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hRe : ∀ st ti, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      K (reenterReview st ti))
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
      | exact ⟨move_step hx hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)⟩
      | (rename_i hg
         exact ⟨reenter_step hx hS hxl hxN hr hw (review_of_guard hg),
          hRe x n hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)
            (by rw [hT]; exact review_of_guard hg)⟩)

/-- One pass keeps every property that the finish, rejoin, review re-entry and move-on keep at any index: the grown
effects, or a wrapped counter (`ProgressEntry.Bad`). -/
theorem pass_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → K (rejoinAttester st ti c))
    (hRe : ∀ st ti, K st → K (reenterReview st ti))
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
      | exact hb
      | exact hRej _ _ _ hb
      | exact hRe _ _ hb
      | exact hMove _ _ _ _ _ hb

/-- **The settle of the attestations keeps every property of a stepping that its moves keep**: each pass keeps it and
the task ids (`SettleFrame.settled_pass`). -/
theorem settle_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → ti < st.s.tasks.length → K (rejoinAttester st ti c))
    (hRe : ∀ st ti, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settleAttestations st) :=
  (SettleRepeat.settle_inv (fun x => (x.s.tasks.map (·.id)).Nodup ∧ K x)
    (fun x hx => ⟨by rw [(settled_pass x hx.1).2.2.1]; exact hx.1, pass_keeps_of K hFin hRej hRe hMove x hx.1 hx.2⟩)
    st ⟨hN, h⟩).2

/-- The settle keeps every property that the finish, rejoin, review re-entry and move-on keep at any index. -/
theorem settle_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti c, K st → K (rejoinAttester st ti c))
    (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settleAttestations st) :=
  SettleRepeat.settle_inv K (pass_preserves K hFin hRej hRe hMove) st h

/-- The distinct task ids of a state that keeps the invariant (`Rows.Contract`). -/
theorem invAt_nodup {P : List (String × Int64)} {s : State} (h : Progress.InvAt P s) :
    (s.tasks.map (·.id)).Nodup := by
  obtain ⟨⟨⟨hN, -⟩, -⟩, -⟩ := h
  exact hN

/-- **The settle of the attestations keeps the invariant within a fact**, from what its finish, rejoin, review re-entry
and move-on keep of it and of the effects (`ProgressEntry.Keeps`, `ProgressEntry.Grows`). -/
theorem settleAttestations_keeps_of {P : List (String × Int64)}
    (hFin : ∀ st, ProgressEntry.Keeps P st → ProgressEntry.Keeps P (finishAttested st))
    (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRej : ∀ st ti c, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      ProgressEntry.Keeps P (rejoinAttester st ti c))
    (hRejG : ∀ st ti c, ProgressEntry.Grows st (rejoinAttester st ti c))
    (hRe : ∀ st ti, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      ProgressEntry.Keeps P (reenterReview st ti))
    (hReG : ∀ st ti, ProgressEntry.Grows st (reenterReview st ti))
    (hMove : ∀ st ti c n w, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ProgressEntry.Keeps P (moveOn st ti c n w))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w))
    (st : Stepping) (h : ProgressEntry.Keeps P st) : ProgressEntry.Keeps P (settleAttestations st) := by
  rcases h with hb | hi
  · exact Or.inl (settle_preserves ProgressEntry.Bad (fun x hx => hx.grows (hFinG x))
      (fun x ti c hx => hx.grows (hRejG x ti c)) (fun x ti hx => hx.grows (hReG x ti))
      (fun x ti c n w hx => hx.grows (hMoveG x ti c n w)) st hb)
  · exact settle_keeps_of (ProgressEntry.Keeps P) hFin hRej hRe hMove st (invAt_nodup hi) (Or.inr hi)

/-- The settle of the attestations only adds effects, keeping their ids, from what its moves do. -/
theorem settleAttestations_grows_of (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRejG : ∀ st ti c, ProgressEntry.Grows st (rejoinAttester st ti c))
    (hReG : ∀ st ti, ProgressEntry.Grows st (reenterReview st ti))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w)) (st : Stepping) :
    ProgressEntry.Grows st (settleAttestations st) :=
  settle_preserves (ProgressEntry.Grows st) (fun x hx => hx.trans (hFinG x))
    (fun x ti c hx => hx.trans (hRejG x ti c))
    (fun x ti hx => hx.trans (hReG x ti)) (fun x ti c n w hx => hx.trans (hMoveG x ti c n w)) st
    (ProgressEntry.Grows.refl st)

/-- **The settle of the attestations keeps the invariant within a fact.** -/
theorem settleAttestations_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleAttestations st) :=
  settleAttestations_keeps_of (fun _ h => ProgressEntry.finishAttested_keeps h) ProgressEntry.grows_finishAttested
    (fun _ ti c h _ => ProgressEntry.rejoinAttester_keeps h ti (c := c)) ProgressEntry.grows_rejoinAttester
    (fun _ _ h hi _ hr _ hok hph => ProgressEntry.reenterReview_keeps h hi hr hok hph (fun _ hx _ => hx))
    ProgressEntry.grows_reenterReview
    (fun _ _ c n w h hi _ hr _ hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    ProgressEntry.grows_moveOn st h

/-- The settle of the attestations only adds effects, keeping their ids. -/
theorem settleAttestations_grows (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  settleAttestations_grows_of ProgressEntry.grows_finishAttested ProgressEntry.grows_rejoinAttester
    ProgressEntry.grows_reenterReview ProgressEntry.grows_moveOn st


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
