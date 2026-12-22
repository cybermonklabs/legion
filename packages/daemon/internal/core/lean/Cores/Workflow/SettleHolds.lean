import Cores.Workflow.SettleAttest
import Cores.Workflow.C5Reach

/-!
# SettleHolds: a wait for a verifying that the attestation settle leaves

LEGION's rule: nothing re-attests or returns an input while a task verifies; a task the guard holds records the verifying
it waits for (`waitVerifying`). `settleAttestations_holds`: a wait for a verifying that the attestation settle leaves was
there before it, or a task verifies once it is done. Each pass of the settle (`settlePass`) leaves such a wait only so
(`settlePass_holds`) and keeps every verifying task, so the settle, that pass repeated, does too. A pass writes that wait
only through `waitVerifying`, which a rejoin calls only where a task verifies; a move on writes the task's own wait, none,
or the wait for its agent (`moveOn_wait`); and no pass of the settle writes a verifying task, so a task that verifies
when a wait is written still verifies at the end (`SettleAttest.settleAttestations_verifying`, here step by step).
-/

namespace Workflow.SettleHolds

open Workflow SettleFrame SettleAttest

/-- An entry writes the entered task's wait, or the agent wait of a busy agent. -/
theorem entry_wait {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    (s'.tasks.getD i default).wait = T'.wait ∨ (s'.tasks.getD i default).wait = WaitAgent := by
  have hw : ∀ X : Task, (X.wait = T'.wait ∨ X.wait = WaitAgent) →
      ((B.s.tasks.set i X).getD i default).wait = T'.wait ∨ ((B.s.tasks.set i X).getD i default).wait = WaitAgent :=
    fun X hX => by rw [getD_set_self hi]; exact hX
  have hwait : ((if HoldPoint T' then { T' with retroHeldTold := [] } else T') : Task).wait = T'.wait ∨
      ((if HoldPoint T' then { T' with retroHeldTold := [] } else T') : Task).wait = WaitAgent := by
    split <;> exact Or.inl rfl
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ (Or.inl rfl)
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ (Or.inr rfl)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => by rw [hout ho]; exact hw _ (by split <;> exact Or.inl rfl)) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait) (fun ho => by rw [hout ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ (Or.inl rfl)
  · rw [hout (h1 hh)]; exact hw _ (Or.inl rfl)

private theorem reran_wait {x out : Stepping} {j : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : rerunEarly x j c e w = (true, out)) :
    (out.s.tasks.getD j default).wait ≠ WaitVerifying := by
  obtain ⟨b, hb, hout⟩ := rerunEarly_shape x j c e w
  rw [h] at hout
  rcases hout with hf | hf | ⟨p, he⟩
  · cases hf
  · cases hf
  · have hids : b.s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
      rcases hb with rfl | rfl
      · rfl
      · rw [recordPassHead_recorded, putTask, map_id_set (SettleFrame.passRecorded_id x j).symm]
    let T := b.s.tasks.getD j default
    let L := mootOwed b (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    let U := { T with «at» := p, wait := "", state := TaskRunning }
    have hL : L.s.tasks = b.s.tasks := mootOwed_tasks _ _ _
    have hLj : j < L.s.tasks.length := by rw [hL, length_of_ids hids]; exact hj
    have hLN : (L.s.tasks.map (·.id)).Nodup := by rw [hL, hids]; exact hN
    have hLi : (L.s.tasks.getD j default).id = U.id := by rw [hL]
    have hti : (taskIndex L.s.tasks U.id).1 = j := by rw [← hLi, taskIndex_nodup hLN hLj]
    obtain ⟨-, -, -, hE⟩ := enters (B := L) (i := j) (T' := U) hLi hti hLj false c (rerunWords U.passedHead) e
    have he' := congrArg Prod.snd he
    change out = _ at he'
    rw [he']
    change ((enter { L with s.tasks := L.s.tasks.set j U } U false c (rerunWords U.passedHead) e).s.tasks.getD j
      default).wait ≠ WaitVerifying
    rcases entry_wait hE hLj with hw | hw <;> rw [hw]
    · decide
    · decide

/-- Neither an early rerun nor the ordinary gate or entry writes a wait for a verifying. -/
theorem moveOn_wait (x : Stepping) (j : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (_hw : (x.s.tasks.getD j default).wait = WaitAttestation) :
    ((moveOn x j c e w).s.tasks.getD j default).wait ≠ WaitVerifying := by
  cases hr : rerunEarly x j c e (workedEnd w) with
  | mk ran ready =>
    cases ran
    · have hF := (rerunEarly_frame x j c e (workedEnd w) hj hN).1
      rw [hr] at hF
      have hJ : j < ready.s.tasks.length := by rw [hF.1.length]; exact hj
      have hNd : (ready.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
      cases hb : (passAttested ready j).1
      · have hP := C5Reach.passAttested_clears ready j hb
        have hlB : j < (passAttested ready j).2.s.tasks.length := by
          rw [(SettleFrame.passAttested_frame ready j).1.1.length]; exact hJ
        have hM := SettleAttest.moveOn_moves x j c e w (s := ready.s)
          (SettleAttest.passAttested_attests ready j) hJ hNd hr hb
        unfold SettleAttest.MovesFrom at hM
        dsimp only at hM
        obtain ⟨hdone, hent⟩ := hM
        by_cases hend : ((passAttested ready j).2.s.tasks.getD j default).«at» + 1 >
            Int64.ofNat ((passAttested ready j).2.s.tasks.getD j default).line.length
        · rw [(hdone hend).1]
          show (((passAttested ready j).2.s.tasks.set j _).getD j default).wait ≠ WaitVerifying
          rw [getD_set_self hlB]
          show ((passAttested ready j).2.s.tasks.getD j default).wait ≠ WaitVerifying
          rw [hP]
          decide
        · rcases entry_wait (hent hend) hlB with h | h
          · rw [h]
            show ((passAttested ready j).2.s.tasks.getD j default).wait ≠ WaitVerifying
            rw [hP]
            decide
          · rw [h]
            decide
      · have hw := ((SettleFrame.passAttested_frame ready j).2 hb hJ).1
        rw [Workflow.moveOn_held hr hb]
        split
        · rw [hw]; decide
        · change ((passAttested ready j).2.s.tasks.getD j default).wait ≠ WaitVerifying
          rw [hw]; decide
    · rw [moveOn_reran hr]
      exact reran_wait hj hN hr

/-- A rejoin of a task that implements leaves the stepping as it was. -/
theorem rejoin_implements (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = true)
    (c : Bool := false) : rejoinAttester x n c = x := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T at hi ⊢
  generalize stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  simp [hi]

/-- A step that writes at most the task at `n` (`Frame`) writes no wait for a verifying at another index. -/
theorem waits_frame {x y : Stepping} {n m : Nat} (hF : Frame n x y) (hmn : m ≠ n)
    (hw : (y.s.tasks.getD m default).wait = WaitVerifying) : (x.s.tasks.getD m default).wait = WaitVerifying := by
  rcases hF.2 m hmn with e | ⟨-, e⟩
  · rw [← e]; exact hw
  · rw [e] at hw; exact absurd hw (by show ("" : String) ≠ WaitVerifying; decide)

/-- **A wait for a verifying one pass of the settle leaves** was there before it, or a task verifies once the pass is
done (LEGION's rule). -/
theorem settlePass_holds (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hw : ((settlePass st).s.tasks.getD j default).wait = WaitVerifying) :
    (st.s.tasks.getD j default).wait = WaitVerifying ∨ aTaskVerifies (settlePass st).s.tasks = true := by
  suffices hQ : ∀ k, ((settlePass st).s.tasks.getD k default).wait = WaitVerifying →
      (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies (settlePass st).s.tasks = true from
    hQ j hw
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact fun k h => Or.inl h
  · have hW := whole_finishAttested st
    have hf : ∀ k, ((finishAttested st).s.tasks.getD k default).wait = WaitVerifying →
        (st.s.tasks.getD k default).wait = WaitVerifying := by
      intro k hk
      rcases hW.2 k with e | ⟨-, e⟩
      · rw [← e]; exact hk
      · rw [e] at hk; exact absurd hk (by show ("" : String) ≠ WaitVerifying; decide)
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun k => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd k with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ ∀ k,
        (x.s.tasks.getD k default).wait = WaitVerifying →
          (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies x.s.tasks = true) _ _ _
      ⟨h0, fun k hk => Or.inl (hf k hk)⟩ ?_).2
    intro n hn x hx
    obtain ⟨hxI, hxQ⟩ := hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hxI.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hxI.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hxI.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hrej : ∀ c k, ((rejoinAttester x n c).s.tasks.getD k default).wait = WaitVerifying →
        (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies (rejoinAttester x n c).s.tasks = true := by
      intro c k hk
      have hF := (rejoin_frame x n c).1
      cases hv : aTaskVerifies x.s.tasks
      · by_cases hkn : k = n
        · rw [hkn] at hk ⊢
          have hsame : rejoinAttester x n c = x → (st.s.tasks.getD n default).wait = WaitVerifying ∨
              aTaskVerifies (rejoinAttester x n c).s.tasks = true := fun he => by
            rw [he] at hk
            rcases hxQ n hk with h | h
            · exact Or.inl h
            · rw [hv] at h; exact absurd h (by decide)
          cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2
          · exact hsame (rejoin_noop x n hok)
          cases hi : implements (x.s.tasks.getD n default)
          · obtain ⟨h1, -⟩ := rejoin_exact x n hxl hi hok hv c
            rw [h1] at hk
            exact absurd hk (by show WaitJoin ≠ WaitVerifying; decide)
          · exact hsame (rejoin_implements x n hi c)
        · rcases hxQ k (waits_frame hF hkn hk) with h | h
          · exact Or.inl h
          · rw [hv] at h; exact absurd h (by decide)
      · right
        refine verifies_frame hF hv fun hnv => ?_
        have h1 : (TaskVerifying == TaskPassed) = false := by decide
        have h2 : (TaskVerifying == TaskRunning) = false := by decide
        have hnh : holdable (x.s.tasks.getD n default) = false := by
          unfold holdable
          rw [hnv, h1, h2]
          simp
        rcases rejoin_of_verifying x n hv c with e | e
        · rw [e]; exact hnv
        · rw [e, waitVerifying_of_not_holdable x n (Or.inl hnh)]; exact hnv
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, rejoin_step hxI (fun _ _ _ _ => hW.2 n), hrej _⟩
    split
    · exact ⟨_, rfl, hxI.skip, hxQ⟩
    rename_i hB
    obtain ⟨hr, hwt⟩ := guard_bools hB
    have hS := hW.2
    have hxS : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default := by
      rcases hxI.2 n (Nat.le_refl n) with e | ⟨hp, -⟩
      · exact e
      · rw [hr] at hp; exact absurd hp (by decide)
    have hxw : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxS]; exact hwt
    have hxr : (x.s.tasks.getD n default).state = TaskRunning := by rw [hxS]; exact hr
    have hmove : ∀ c e w, ∀ k, ((moveOn x n c e w).s.tasks.getD k default).wait = WaitVerifying →
        (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies (moveOn x n c e w).s.tasks = true := by
      intro c e w k hk
      have hF := (moveOn_frame x n c e w hxl hxN).1
      by_cases hkn : k = n
      · rw [hkn] at hk
        exact absurd hk (moveOn_wait x n c e w hxl hxN hxw)
      · rcases hxQ k (waits_frame hF hkn hk) with h | h
        · exact Or.inl h
        · right
          refine verifies_frame hF h fun hnv => ?_
          rw [hxr] at hnv
          exact absurd hnv (by decide)
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hxI.skip, hxQ⟩
      | with_reducible exact ⟨rejoin_step hxI (fun _ _ _ _ => hS n), hrej _⟩
      | with_reducible exact ⟨move_step hxI hS hxl hxN hr hwt _ _ _ (endingOf_task _ _ _ _ _), hmove _ _ _⟩

/-- A task verifies after a part of the settle where one did before it, where the part keeps the tasks' ids and leaves
each verifying task as it was. -/
theorem verifies_kept {x y : Stepping} (hl : y.s.tasks.map (·.id) = x.s.tasks.map (·.id))
    (hk : ∀ j, (x.s.tasks.getD j default).state = TaskVerifying → y.s.tasks.getD j default = x.s.tasks.getD j default)
    (hv : aTaskVerifies x.s.tasks = true) : aTaskVerifies y.s.tasks = true := by
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  exact verifies_at (by rw [length_of_ids hl]; exact hm) (by rw [hk m hmv]; exact hmv)

/-- **A wait for a verifying the attestation settle leaves** was there before it, or a task verifies once it is done
(LEGION's rule): each pass leaves such a wait only so (`settlePass_holds`), and keeps every verifying task
(`SettleAttest.settlePass_verifying`), so the settle, that pass repeated, does too. -/
theorem settleAttestations_holds (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hw : ((settleAttestations st).s.tasks.getD j default).wait = WaitVerifying) :
    (st.s.tasks.getD j default).wait = WaitVerifying ∨ aTaskVerifies (settleAttestations st).s.tasks = true :=
  SettleRepeat.settle_from (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(settled_pass x hx).2.2.1]; exact hx)
    (fun a x => ∀ k, (x.s.tasks.getD k default).wait = WaitVerifying →
      (a.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies x.s.tasks = true)
    (fun a x hxN hR k hk => by
      have hP : aTaskVerifies x.s.tasks = true → aTaskVerifies (settlePass x).s.tasks = true :=
        verifies_kept (settled_pass _ hxN).2.2.1 (fun i hi => settlePass_verifying _ hxN hi)
      rcases settlePass_holds _ hxN hk with h | h
      · rcases hR k h with h | h
        · exact Or.inl h
        · exact Or.inr (hP h)
      · exact Or.inr h)
    st st hN (fun _ h => Or.inl h) j hw

/-- info: 'Workflow.SettleHolds.moveOn_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_wait
/-- info: 'Workflow.SettleHolds.settleAttestations_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_holds

end Workflow.SettleHolds
