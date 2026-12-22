import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.ProgressEntryMoves
import Cores.ProgressLine.Workflow.ProgressEntryAttest

namespace ProgressLine
open _root_.Workflow

/-!
# The settle of the attestations keeps the invariant within a fact

`settleAttestations` (`Step.lean`) repeats its pass (`settlePassDone`: the rerun of the done attesters, `rerunDone`,
then `settlePass`) until a pass changes nothing, at most one pass more than the tasks (`settleRounds`). The rerun
rejoins each done attester `rerunsDone` takes (`rejoinAttester`), its own work on main or not (LEGION 2026-12-18
20:55Z: a rejoin keeps the invariant whatever task it takes). `settlePass` runs `finishAttested`, then passes over
the tasks it left: it rejoins an attester (`rejoinAttester`: a stale join, own evidence for an input it reads that is
stale, `ownEvidenceStale`, or, waiting for its attestation, work that does not stand, a rejection, a join no longer
current or stale own evidence), or enters a review again whose approval is not of the pull request's head
(`reenterReview`, R13's stale-pass rerun), or moves on a task that waits for its attestation (`moveOn`), or leaves the
task. Each move is of the task at the pass's index, which a pass finds by its id (`SettleFrame.settled_pass`), and a
task the pass moves on or enters again runs, waits for its attestation and stands at a step, as the pass's guard read
it on the list `finishAttested` left: no earlier move of the pass changed it but to make it done, which a running task
is not made.

`pass_keeps_of` proves this of `settlePass` for any property of a stepping that `finishAttested`, `rejoinAttester` at
an index of the list (each of the pass's rejoins), `reenterReview` of a running task at a review step and `moveOn` of a
running task at a step keep; `rerun_keeps_of` of the rerun (a rejoin past the tasks moves nothing, `rejoin_past`);
`passDone_keeps_of` of the whole pass; `settle_keeps_of` lifts it over the passes (`rounds_keeps_of`: a pass keeps the
ids, so distinct ids stay distinct); `settleAttestations_keeps` instantiates it with the invariant within a fact
(`ProgressEntry.Keeps`).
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
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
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
      | exact ⟨move_step hx hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)⟩
      | (rename_i hg
         exact ⟨reenter_step hx hS hxl hxN hr hw (review_of_guard hg),
          hRe x n hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)
            (by rw [hT]; exact review_of_guard hg)⟩)

/-- One pass of the settle (`settlePass`) keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`reenterReview` and `moveOn` keep at any index: the grown effects, or a wrapped counter (`ProgressEntry.Bad`). -/
theorem pass_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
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
      | exact hRej _ _ hb
      | exact hRe _ _ hb
      | exact hMove _ _ _ _ _ hb

/-- A rejoin at an index past the tasks moves nothing: the default task stands at no attesting step. -/
theorem rejoin_past (st : Stepping) (ti : Nat) (h : st.s.tasks.length ≤ ti) : rejoinAttester st ti = st := by
  have hd : st.s.tasks.getD ti default = default := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  unfold rejoinAttester
  simp only [Id.run, hd]
  have h1 : (stepAt (default : Task) (firstAttesting default)).2 = false := by decide
  simp [h1]
  rfl

/-- The rerun of the done attesters keeps every property of a stepping that a rejoin at an index of the list keeps. -/
theorem rerun_keeps_of (K : Stepping → Prop)
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti)) (st : Stepping) (h : K st) :
    K (rerunDone st) := by
  refine SettleRepeat.rerunDone_inv K (fun x ti hx => ?_) st h
  by_cases hi : ti < x.s.tasks.length
  · exact hRej x ti hx hi
  · rw [rejoin_past x ti (Nat.le_of_not_lt hi)]
    exact hx

/-- One whole pass of the settle (`settlePassDone`: the rerun, then `settlePass`) keeps every property of a stepping
that its moves keep: the rerun keeps the ids (`RerunDone.rerunDone_ids`). -/
theorem passDone_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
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
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settlePassDone st) :=
  pass_keeps_of K hFin hRej hRe hMove (rerunDone st) (by rw [RerunDone.rerunDone_ids]; exact hN)
    (rerun_keeps_of K hRej st h)

/-- One whole pass of the settle (`settlePassDone`) keeps every property of a stepping that `finishAttested`,
`rejoinAttester`, `reenterReview` and `moveOn` keep at any index. -/
theorem passDone_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settlePassDone st) :=
  SettleRepeat.passDone_inv K hRej (pass_preserves K hFin hRej hRe hMove) st h

/-- The passes of the settle keep every property one whole pass keeps of a stepping whose task ids are distinct: a
pass keeps the ids (`SettleFrame.settled_passDone`). -/
theorem rounds_keeps_of (K : Stepping → Prop)
    (hPass : ∀ st, (st.s.tasks.map (·.id)).Nodup → K st → K (settlePassDone st)) :
    ∀ (fuel : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup → K st → K (settleRounds fuel st)
  | 0, _, _, h => h
  | fuel + 1, st, hN, h => by
    have h1 := hPass st hN h
    have hN1 : ((settlePassDone st).s.tasks.map (·.id)).Nodup := by
      rw [(settled_passDone st hN).2.2.1]; exact hN
    unfold settleRounds
    dsimp only
    split
    · exact h1
    · exact rounds_keeps_of K hPass fuel _ hN1 h1

/-- **The settle of the attestations keeps every property of a stepping that its moves keep.** -/
theorem settle_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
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
  rounds_keeps_of K (passDone_keeps_of K hFin hRej hRe hMove) _ st hN h

/-- The passes of the settle keep every property one whole pass keeps. -/
theorem rounds_preserves (K : Stepping → Prop) (hPass : ∀ st, K st → K (settlePassDone st)) :
    ∀ (fuel : Nat) (st : Stepping), K st → K (settleRounds fuel st)
  | 0, _, h => h
  | fuel + 1, st, h => by
    have h1 := hPass st h
    unfold settleRounds
    dsimp only
    split
    · exact h1
    · exact rounds_preserves K hPass fuel _ h1

/-- The settle of the attestations keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`reenterReview` and `moveOn` keep at any index. -/
theorem settle_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settleAttestations st) :=
  rounds_preserves K (passDone_preserves K hFin hRej hRe hMove) _ st h

/-- The distinct task ids of a state that keeps the invariant (`Rows.Contract`). -/
theorem invAt_nodup {P : List (String × Int64)} {s : State} (h : Progress.InvAt P s) :
    (s.tasks.map (·.id)).Nodup := by
  obtain ⟨⟨⟨hN, -⟩, -⟩, -⟩ := h
  exact hN

/-- **The settle of the attestations keeps the invariant within a fact**, from what `finishAttested`,
`rejoinAttester`, `reenterReview` and `moveOn` keep of it and of the effects (`ProgressEntry.Keeps`,
`ProgressEntry.Grows`). -/
theorem settleAttestations_keeps_of {P : List (String × Int64)}
    (hFin : ∀ st, ProgressEntry.Keeps P st → ProgressEntry.Keeps P (finishAttested st))
    (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRej : ∀ st ti, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      ProgressEntry.Keeps P (rejoinAttester st ti))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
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
      (fun x ti hx => hx.grows (hRejG x ti)) (fun x ti hx => hx.grows (hReG x ti))
      (fun x ti c n w hx => hx.grows (hMoveG x ti c n w)) st hb)
  · exact settle_keeps_of (ProgressEntry.Keeps P) hFin hRej hRe hMove st (invAt_nodup hi) (Or.inr hi)

/-- The settle of the attestations only adds effects, keeping their ids, from what its moves do. -/
theorem settleAttestations_grows_of (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
    (hReG : ∀ st ti, ProgressEntry.Grows st (reenterReview st ti))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w)) (st : Stepping) :
    ProgressEntry.Grows st (settleAttestations st) :=
  settle_preserves (ProgressEntry.Grows st) (fun x hx => hx.trans (hFinG x)) (fun x ti hx => hx.trans (hRejG x ti))
    (fun x ti hx => hx.trans (hReG x ti)) (fun x ti c n w hx => hx.trans (hMoveG x ti c n w)) st
    (ProgressEntry.Grows.refl st)

/-- **One whole pass of the settle keeps the invariant within a fact.** -/
theorem settlePassDone_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settlePassDone st) := by
  rcases h with hb | hi
  · exact Or.inl (passDone_preserves ProgressEntry.Bad (fun x hx => hx.grows (ProgressEntry.grows_finishAttested x))
      (fun x ti hx => hx.grows (ProgressEntry.grows_rejoinAttester x ti))
      (fun x ti hx => hx.grows (ProgressEntry.grows_reenterReview x ti))
      (fun x ti c n w hx => hx.grows (ProgressEntry.grows_moveOn x ti c n w)) st hb)
  · exact passDone_keeps_of (ProgressEntry.Keeps P) (fun _ h => ProgressEntry.finishAttested_keeps h)
      (fun _ ti h _ => ProgressEntry.rejoinAttester_keeps h ti)
      (fun _ _ h hi _ hr _ hok hph => ProgressEntry.reenterReview_keeps h hi hr hok hph (fun _ hx _ => hx))
      (fun _ _ c n w h hi _ hr _ hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
      st (invAt_nodup hi) (Or.inr hi)

/-- One whole pass of the settle only adds effects, keeping their ids. -/
theorem settlePassDone_grows (st : Stepping) : ProgressEntry.Grows st (settlePassDone st) :=
  passDone_preserves (ProgressEntry.Grows st) (fun x hx => hx.trans (ProgressEntry.grows_finishAttested x))
    (fun x ti hx => hx.trans (ProgressEntry.grows_rejoinAttester x ti))
    (fun x ti hx => hx.trans (ProgressEntry.grows_reenterReview x ti))
    (fun x ti c n w hx => hx.trans (ProgressEntry.grows_moveOn x ti c n w)) st (ProgressEntry.Grows.refl st)

/-- **The settle of the attestations keeps the invariant within a fact.** -/
theorem settleAttestations_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleAttestations st) :=
  settleAttestations_keeps_of (fun _ h => ProgressEntry.finishAttested_keeps h) ProgressEntry.grows_finishAttested
    (fun _ ti h _ => ProgressEntry.rejoinAttester_keeps h ti) ProgressEntry.grows_rejoinAttester
    (fun _ _ h hi _ hr _ hok hph => ProgressEntry.reenterReview_keeps h hi hr hok hph (fun _ hx _ => hx))
    ProgressEntry.grows_reenterReview
    (fun _ _ c n w h hi _ hr _ hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    ProgressEntry.grows_moveOn st h

/-- The settle of the attestations only adds effects, keeping their ids. -/
theorem settleAttestations_grows (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  settleAttestations_grows_of ProgressEntry.grows_finishAttested ProgressEntry.grows_rejoinAttester
    ProgressEntry.grows_reenterReview ProgressEntry.grows_moveOn st


/-- info: 'ProgressLine.Workflow.ProgressReport.pass_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_keeps_of
/-- info: 'ProgressLine.Workflow.ProgressReport.rerun_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_keeps_of
/-- info: 'ProgressLine.Workflow.ProgressReport.passDone_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passDone_keeps_of
/-- info: 'ProgressLine.Workflow.ProgressReport.settle_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps_of
/-- info: 'ProgressLine.Workflow.ProgressReport.settle_preserves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_preserves
/--
info: 'ProgressLine.Workflow.ProgressReport.settleAttestations_keeps_of' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settleAttestations_keeps_of
/--
info: 'ProgressLine.Workflow.ProgressReport.settleAttestations_grows_of' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settleAttestations_grows_of
/-- info: 'ProgressLine.Workflow.ProgressReport.settlePassDone_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePassDone_keeps
/-- info: 'ProgressLine.Workflow.ProgressReport.settlePassDone_grows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePassDone_grows

/--
info: 'ProgressLine.Workflow.ProgressReport.settleAttestations_keeps' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settleAttestations_keeps

end Workflow.ProgressReport

end ProgressLine
