import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressEntryAttest

/-!
# The settle of the attestations keeps the invariant within a fact

`settleAttestations` (`Step.lean`) repeats its round (`attestRound`: the owner's sign-off pass, `settleSignOffs`, then
the pass, `settlePass`) until a round changes nothing, at most one round more than the tasks (`settleRounds`). The pass
runs `finishAttested`, then passes over the tasks it left: it rejoins an attester (`rejoinAttester`: a stale join of an
attester that implements nothing and has started, on main or not; or, waiting for its attestation with its work
standing, a rejection, an unreported reviewer's row or a join no longer current of an attester that implements nothing),
or moves on a task that waits for its attestation (`moveOn`, then `acceptedMove`, which marks the accepted place on the
starts a move out of the owner's acceptance emits), or
leaves the task. Each move is of the task at the pass's index, which the pass finds by its id
(`SettleFrame.settled_pass`), and a task the pass moves on runs, waits for its attestation and stands at a step, as
the pass's guard read it on the list `finishAttested` left: no earlier move of the pass changed it but to make it done,
which a running task is not made. The sign-off pass moves each task signed off at its acceptance, which runs at a step
(`moveOn`, then `acceptedMove`).

`SignOffRest.settlePass_of` proves this of one pass for any property of a stepping that `finishAttested`,
`rejoinAttester` at an index of the list, `moveOn` of a running task at a step and `acceptedMove` keep, and
`SignOffRest.settleAttestations_of` lifts it over the rounds with the sign-off pass's moves of a running task at a step
(a round keeps the ids, so distinct ids stay distinct; `settle_keeps_of`); `settleAttestations_keeps` instantiates it
with the invariant within a fact (`ProgressEntry.Keeps`). `acceptedMove` writes no field the invariant reads and keeps
every effect's id (`acceptedMove_keeps`, `grows_acceptedMove`).
-/

namespace Workflow.ProgressReport

open Workflow SettleFrame

/-- The sign-off's mark of the accepted place (`acceptedMove`) keeps the state and every effect's id. -/
theorem grows_acceptedMove (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    ProgressEntry.Grows x (acceptedMove p t n x) :=
  ⟨[], (acceptedMove_map (·.id) (fun _ => rfl) p t n x).trans (List.append_nil _).symm,
    Or.inl (congrArg (·.lastEffect) (acceptedMove_s p t n x))⟩

/-- The sign-off's mark of the accepted place (`acceptedMove`) keeps the invariant within a fact. -/
theorem acceptedMove_keeps {P : List (String × Int64)} {x : Stepping} (h : ProgressEntry.Keeps P x) (p : Phase)
    (t : Task) (n : Nat) : ProgressEntry.Keeps P (acceptedMove p t n x) :=
  h.frame (by rw [acceptedMove_s]; exact ProgressEntry.Same.refl _) (grows_acceptedMove p t n x)
/-- One pass of the settle (`settlePass`) keeps every property of a stepping that its moves keep. -/
theorem pass_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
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
    · exact ⟨_, rfl, rejoin_step hx (fun _ _ _ _ => hS n), hRej x n hK hxl⟩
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
      | with_reducible exact ⟨rejoin_step hx (fun _ _ _ _ => hS n), hRej x n hK hxl⟩
      | exact ⟨move_step hx hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
          hMove x n _ _ _ hK hxl hxN (by rw [hT]; exact hr) (by rw [hT]; exact hw) (by rw [hT]; exact hok)⟩

/-- One pass of the settle (`settlePass`) keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`moveOn` and `acceptedMove` keep at any index: the grown effects, or a wrapped counter (`ProgressEntry.Bad`). -/
theorem pass_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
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
      | exact hAcc _ _ _ _ (hMove _ _ _ _ _ hb)

/-- The sign-off pass (`settleSignOffs`) keeps every property of a stepping that `moveOn` and `acceptedMove` keep at
any index. -/
theorem signOffs_preserves (K : Stepping → Prop) (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st)) (st : Stepping) (h : K st) : K (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of K (fun _ _ _ _ _ _ _ _ hK => hAcc _ _ _ _ (hMove _ _ _ _ _ hK)) st h

/-- **The settle of the attestations keeps every property of a stepping that its moves keep**: each round is the
sign-off pass, whose moves move a task signed off (`hSign`), then the pass, and keeps the task ids
(`SignOffRest.settleAttestations_of`). -/
theorem settle_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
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
  SignOffRest.settleAttestations_of K hFin hRej hMove hAcc hSign st hN h

/-- The settle of the attestations keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`moveOn` and `acceptedMove` keep at any index: each round's sign-off pass and pass do. -/
theorem settle_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (st : Stepping) (h : K st) : K (settleAttestations st) :=
  SettleRepeat.settle_inv_of K (pass_preserves K hFin hRej hMove hAcc) (signOffs_preserves K hMove hAcc) st h

/-- The distinct task ids of a state that keeps the invariant (`Rows.Contract`). -/
theorem invAt_nodup {P : List (String × Int64)} {s : State} (h : Progress.InvAt P s) :
    (s.tasks.map (·.id)).Nodup := by
  obtain ⟨⟨⟨hN, -⟩, -⟩, -⟩ := h
  exact hN

/-- **The settle of the attestations keeps the invariant within a fact**, from what `finishAttested`,
`rejoinAttester` and `moveOn` keep of it and of the effects (`ProgressEntry.Keeps`, `ProgressEntry.Grows`): `hMove` of
the pass's moves of a task that waits for its attestation, `hSignMove` of the sign-off pass's moves of a task signed off
at its acceptance, which runs at a step. -/
theorem settleAttestations_keeps_of {P : List (String × Int64)}
    (hFin : ∀ st, ProgressEntry.Keeps P st → ProgressEntry.Keeps P (finishAttested st))
    (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRej : ∀ st ti, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      ProgressEntry.Keeps P (rejoinAttester st ti))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
    (hMove : ∀ st ti c n w, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ProgressEntry.Keeps P (moveOn st ti c n w))
    (hSignMove : ∀ st ti c n w, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ProgressEntry.Keeps P (moveOn st ti c n w))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w))
    (st : Stepping) (h : ProgressEntry.Keeps P st) : ProgressEntry.Keeps P (settleAttestations st) := by
  rcases h with hb | hi
  · exact Or.inl (settle_preserves ProgressEntry.Bad (fun x hx => hx.grows (hFinG x))
      (fun x ti hx => hx.grows (hRejG x ti)) (fun x ti c n w hx => hx.grows (hMoveG x ti c n w))
      (fun x p t n hx => hx.grows (grows_acceptedMove p t n x)) st hb)
  · refine settle_keeps_of (ProgressEntry.Keeps P) hFin hRej hMove (fun _ p t n h => acceptedMove_keeps h p t n)
      (fun b ti t hb hlt hNb hcur hs => ?_) st (invAt_nodup hi) (Or.inr hi)
    have hok : (stepAt t t.«at»).2 = true ∧ t.state = TaskRunning := by
      unfold signedOff at hs
      generalize stepAt t t.«at» = q at hs ⊢
      obtain ⟨step, ok⟩ := q
      simp only [Bool.and_eq_true, beq_iff_eq] at hs
      exact ⟨hs.1.1.1.1, hs.1.1.1.2⟩
    exact acceptedMove_keeps (hSignMove b ti _ _ _ hb hlt hNb (by rw [hcur]; exact hok.2) (by rw [hcur]; exact hok.1))
      _ _ _

/-- The settle of the attestations only adds effects, keeping their ids, from what its moves do. -/
theorem settleAttestations_grows_of (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w)) (st : Stepping) :
    ProgressEntry.Grows st (settleAttestations st) :=
  settle_preserves (ProgressEntry.Grows st) (fun x hx => hx.trans (hFinG x)) (fun x ti hx => hx.trans (hRejG x ti))
    (fun x ti c n w hx => hx.trans (hMoveG x ti c n w)) (fun x p t n hx => hx.trans (grows_acceptedMove p t n x)) st
    (ProgressEntry.Grows.refl st)

/-- **The settle of the attestations keeps the invariant within a fact.** -/
theorem settleAttestations_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleAttestations st) :=
  settleAttestations_keeps_of (fun _ h => ProgressEntry.finishAttested_keeps h) ProgressEntry.grows_finishAttested
    (fun _ ti h _ => ProgressEntry.rejoinAttester_keeps h ti) ProgressEntry.grows_rejoinAttester
    (fun _ _ c n w h hi _ hr _ hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    (fun _ _ c n w h hi _ hr hok => ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    ProgressEntry.grows_moveOn st h

/-- The settle of the attestations only adds effects, keeping their ids. -/
theorem settleAttestations_grows (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  settleAttestations_grows_of ProgressEntry.grows_finishAttested ProgressEntry.grows_rejoinAttester
    ProgressEntry.grows_moveOn st


/-- info: 'Workflow.ProgressReport.grows_acceptedMove' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms grows_acceptedMove
/-- info: 'Workflow.ProgressReport.acceptedMove_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acceptedMove_keeps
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
