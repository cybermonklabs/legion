import Cores.Workflow.SettleAttest
import Cores.Workflow.C5Reach

/-!
# SettleHolds: a wait for a verifying that the attestation settle leaves (INFRA-3570)

LEGION's rule: nothing re-attests or returns an input while a task verifies; a task the guard holds records the verifying
it waits for (`waitVerifying`). `settleAttestations_holds`: a wait for a verifying that the attestation settle leaves was
there before it, or a task verifies once it is done. The settle writes that wait only through `waitVerifying`, which a
rejoin calls only where a task verifies; a move on writes the task's own wait, none, or the wait for its agent
(`moveOn_wait`); and no pass of the settle writes a verifying task, so a task that verifies when a wait is written still
verifies at the end (`SettleAttest.settleAttestations_verifying`, here step by step).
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

/-- A move on of a task waiting for its attestation writes no wait for a verifying: held at the merge's gate it waits
for its attestation; else its wait left, it is done or passed, or enters its next place, waiting for nothing or for its
agent. -/
theorem moveOn_wait (x : Stepping) (j : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) :
    ((moveOn x j c e w).s.tasks.getD j default).wait ≠ WaitVerifying := by
  cases hb : (passAttested x j).1
  · have hP := C5Reach.passAttested_clears x j hb
    have hlB : j < (passAttested x j).2.s.tasks.length := by
      rw [(SettleFrame.passAttested_frame x j).1.1.length]; exact hj
    have hM := SettleAttest.moveOn_moves x j c e w (s := x.s) (SettleAttest.passAttested_attests x j) hj hN hb
    unfold SettleAttest.MovesFrom at hM
    dsimp only at hM
    obtain ⟨hdone, hent⟩ := hM
    by_cases hend : ((passAttested x j).2.s.tasks.getD j default).«at» + 1 >
        Int64.ofNat ((passAttested x j).2.s.tasks.getD j default).line.length
    · rw [(hdone hend).1]
      show (((passAttested x j).2.s.tasks.set j _).getD j default).wait ≠ WaitVerifying
      rw [getD_set_self hlB]
      show ((passAttested x j).2.s.tasks.getD j default).wait ≠ WaitVerifying
      rw [hP]
      decide
    · rcases entry_wait (hent hend) hlB with h | h
      · rw [h]
        show ((passAttested x j).2.s.tasks.getD j default).wait ≠ WaitVerifying
        rw [hP]
        decide
      · rw [h]
        decide
  · rw [SettleAttest.moveOn_held x j c e w hb hw, ((SettleFrame.passAttested_frame x j).2 hb hj).1]
    decide

/-- A rejoin of a task that implements leaves the stepping as it was. -/
theorem rejoin_implements (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = true) :
    rejoinAttester x n = x := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T at hi ⊢
  generalize stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  simp [hi]

/-- A task of `x` at `m` that verifies makes a task of `x` verify. -/
theorem verifies_of {x : Stepping} {m : Nat} (hm : m < x.s.tasks.length)
    (hmv : (x.s.tasks.getD m default).state = TaskVerifying) : aTaskVerifies x.s.tasks = true := by
  cases h : aTaskVerifies x.s.tasks
  · exfalso
    have hmem : x.s.tasks.getD m default ∈ x.s.tasks := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some]
      exact List.getElem_mem hm
    exact aTaskVerifies_eq_false.mp h _ hmem hmv
  · rfl

/-- Where a task of `x` verifies, one stands at an index. -/
theorem verifying_at {x : Stepping} (hv : aTaskVerifies x.s.tasks = true) :
    ∃ m, m < x.s.tasks.length ∧ (x.s.tasks.getD m default).state = TaskVerifying := by
  unfold aTaskVerifies at hv
  obtain ⟨t, ht, htv⟩ := List.any_eq_true.mp hv
  obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem ht
  refine ⟨m, hm, ?_⟩
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some]
  simpa using htv

/-- A step that writes at most the task at `n` (`Frame`), and keeps that task verifying where it does, keeps a task
verifying. -/
theorem verifies_frame {x y : Stepping} {n : Nat} (hF : Frame n x y) (hv : aTaskVerifies x.s.tasks = true)
    (hn : (x.s.tasks.getD n default).state = TaskVerifying → (y.s.tasks.getD n default).state = TaskVerifying) :
    aTaskVerifies y.s.tasks = true := by
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  refine verifies_of (m := m) (by rw [hF.1.length]; exact hm) ?_
  by_cases h : m = n
  · rw [h] at hmv ⊢; exact hn hmv
  · rcases hF.2 m h with e | ⟨hp, -⟩
    · rw [e]; exact hmv
    · rw [hmv] at hp; exact absurd hp (by decide)

/-- A step that writes at most the task at `n` (`Frame`) writes no wait for a verifying at another index. -/
theorem waits_frame {x y : Stepping} {n m : Nat} (hF : Frame n x y) (hmn : m ≠ n)
    (hw : (y.s.tasks.getD m default).wait = WaitVerifying) : (x.s.tasks.getD m default).wait = WaitVerifying := by
  rcases hF.2 m hmn with e | ⟨-, e⟩
  · rw [← e]; exact hw
  · rw [e] at hw; exact absurd hw (by show ("" : String) ≠ WaitVerifying; decide)

/-- **A wait for a verifying the attestation settle leaves** was there before it, or a task verifies once it is done
(LEGION's rule, INFRA-3570). -/
theorem settleAttestations_holds (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hw : ((settleAttestations st).s.tasks.getD j default).wait = WaitVerifying) :
    (st.s.tasks.getD j default).wait = WaitVerifying ∨ aTaskVerifies (settleAttestations st).s.tasks = true := by
  suffices hQ : ∀ k, ((settleAttestations st).s.tasks.getD k default).wait = WaitVerifying →
      (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies (settleAttestations st).s.tasks = true from
    hQ j hw
  unfold settleAttestations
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
      rcases hd k with h | ⟨-, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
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
    have hrej : ∀ k, ((rejoinAttester x n).s.tasks.getD k default).wait = WaitVerifying →
        (st.s.tasks.getD k default).wait = WaitVerifying ∨ aTaskVerifies (rejoinAttester x n).s.tasks = true := by
      intro k hk
      have hF := (rejoin_frame x n).1
      cases hv : aTaskVerifies x.s.tasks
      · by_cases hkn : k = n
        · rw [hkn] at hk ⊢
          have hsame : rejoinAttester x n = x → (st.s.tasks.getD n default).wait = WaitVerifying ∨
              aTaskVerifies (rejoinAttester x n).s.tasks = true := fun he => by
            rw [he] at hk
            rcases hxQ n hk with h | h
            · exact Or.inl h
            · rw [hv] at h; exact absurd h (by decide)
          cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2
          · exact hsame (rejoin_noop x n hok)
          cases hi : implements (x.s.tasks.getD n default)
          · obtain ⟨h1, -⟩ := rejoin_exact x n hxl hi hok hv
            rw [h1] at hk
            exact absurd hk (by show WaitJoin ≠ WaitVerifying; decide)
          · exact hsame (rejoin_implements x n hi)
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
        rcases rejoin_of_verifying x n hv with e | e
        · rw [e]; exact hnv
        · rw [e, waitVerifying_of_not_holdable x n (Or.inl hnh)]; exact hnv
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, rejoin_step hxI hW.2, hrej⟩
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
      | with_reducible exact ⟨rejoin_step hxI hS, hrej⟩
      | with_reducible exact ⟨move_step hxI hS hxl hxN hr hwt _ _ _ (endingOf_task _ _ _ _ _), hmove _ _ _⟩

/-- **A task that verifies at any step of the attestation settle's loop verifies when the loop is done**: the rejoin
of a stepping a task of which verifies is the wait for that verifying, which keeps every state, and a move takes a
running task, so no pass of the loop makes a verifying task another (LEGION's rule, INFRA-3570). -/
theorem settleAt_verifies (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) {k : Nat}
    (hv : aTaskVerifies (SettleAttest.settleAt st k).s.tasks = true) :
    aTaskVerifies (settleAttestations st).s.tasks = true := by
  have hW := whole_finishAttested st
  have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length := length_of_ids hids
  -- the loop, carrying its index and what it has kept
  have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
    obtain ⟨⟨ha', hm, hid, l, hl'⟩, hd⟩ := hW
    refine ⟨⟨ha', hm, hid, l, hl', fun j => ?_⟩, fun j _ => DoneOrSame.refl _⟩
    rcases hd j with h | ⟨-, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
  have key : (Inv st (finishAttested st).s.tasks (finishAttested st).s.tasks.length
        (forIn (finishAttested st).s.tasks (finishAttested st) (settleBody (finishAttested st).s)).run ∧
      (forIn (finishAttested st).s.tasks (finishAttested st) (settleBody (finishAttested st).s)).run =
        SettleAttest.settleAt st (finishAttested st).s.tasks.length) ∧
      ∀ j, j ≤ (finishAttested st).s.tasks.length →
        aTaskVerifies (SettleAttest.settleAt st j).s.tasks = true →
        aTaskVerifies (forIn (finishAttested st).s.tasks (finishAttested st)
          (settleBody (finishAttested st).s)).run.s.tasks = true := by
    refine forIn_pos (P := fun n x => (Inv st (finishAttested st).s.tasks n x ∧
        x = SettleAttest.settleAt st n) ∧ ∀ j, j ≤ n →
          aTaskVerifies (SettleAttest.settleAt st j).s.tasks = true → aTaskVerifies x.s.tasks = true)
      _ _ _ ⟨⟨h0, rfl⟩, fun j hj hvj => by
        have hj0 : j = 0 := Nat.le_zero.mp hj
        subst hj0
        exact hvj⟩ ?_
    intro n hn x hx
    obtain ⟨⟨hxI, hxAt⟩, hxV⟩ := hx
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hxI.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hxI.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hxI.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hrej : aTaskVerifies x.s.tasks = true → aTaskVerifies (rejoinAttester x n).s.tasks = true := by
      intro hvx
      refine verifies_frame (rejoin_frame x n).1 hvx fun hnv => ?_
      have h1 : (TaskVerifying == TaskPassed) = false := by decide
      have h2 : (TaskVerifying == TaskRunning) = false := by decide
      have hnh : holdable (x.s.tasks.getD n default) = false := by
        unfold holdable
        rw [hnv, h1, h2]
        simp
      rcases rejoin_of_verifying x n hvx with e | e
      · rw [e]; exact hnv
      · rw [e, waitVerifying_of_not_holdable x n (Or.inl hnh)]; exact hnv
    have hVof : ∀ y : Stepping, (aTaskVerifies x.s.tasks = true → aTaskVerifies y.s.tasks = true) →
        y = SettleAttest.settleAt st (n + 1) → ∀ j, j ≤ n + 1 →
        aTaskVerifies (SettleAttest.settleAt st j).s.tasks = true → aTaskVerifies y.s.tasks = true := by
      intro y hyv hyAt j hj hvj
      rcases Nat.lt_or_ge j (n + 1) with hjn | hjn
      · exact hyv (hxV j (by omega) hvj)
      · have hjeq : j = n + 1 := by omega
        subst hjeq
        rw [← hyAt] at hvj
        exact hvj
    -- the pass yields the settle's next stepping, `settleAt st (n + 1)`; read it by the branch the body takes
    have hyield := SettleAttest.settleBody_yield (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x
    refine ⟨_, hyield, ?_⟩
    have hnext : settleStep (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x =
        SettleAttest.settleAt st (n + 1) := by
      rw [SettleAttest.settleAt_succ st hn, hxAt]
    generalize settleStep (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x = Y at hyield hnext ⊢
    suffices hY : Inv st (finishAttested st).s.tasks (n + 1) Y ∧
        (aTaskVerifies x.s.tasks = true → aTaskVerifies Y.s.tasks = true) from
      ⟨⟨hY.1, hnext⟩, hVof _ hY.2 hnext⟩
    have hS := hW.2
    unfold settleBody at hyield
    dsimp only [Id.run, pure, bind] at hyield
    rw [hti] at hyield
    try dsimp only at hyield
    split at hyield
    · injection hyield with e
      subst e
      exact ⟨rejoin_step hxI hS, hrej⟩
    split at hyield
    · injection hyield with e
      subst e
      exact ⟨hxI.skip, fun hvx => hvx⟩
    rename_i hB
    obtain ⟨hr, hwt⟩ := guard_bools hB
    have hxS : x.s.tasks.getD n default = (finishAttested st).s.tasks.getD n default := by
      rcases hxI.2 n (Nat.le_refl n) with e | ⟨hp, -⟩
      · exact e
      · rw [hr] at hp; exact absurd hp (by decide)
    have hxr : (x.s.tasks.getD n default).state = TaskRunning := by rw [hxS]; exact hr
    have hmove : ∀ c e w, aTaskVerifies x.s.tasks = true →
        aTaskVerifies (moveOn x n c e w).s.tasks = true := fun c e w hvx =>
      verifies_frame (moveOn_frame x n c e w hxl hxN).1 hvx fun hnv => by
        rw [hxr] at hnv
        exact absurd hnv (by decide)
    repeat' split at hyield
    all_goals (injection hyield with e; subst e)
    all_goals first
      | exact ⟨hxI.skip, fun hvx => hvx⟩
      | exact ⟨rejoin_step hxI hS, hrej⟩
      | exact ⟨move_step hxI hS hxl hxN hr hwt _ _ _ (endingOf_task _ _ _ _ _), hmove _ _ _⟩
  have hfinal : settleAttestations st =
      (forIn (finishAttested st).s.tasks (finishAttested st) (settleBody (finishAttested st).s)).run := by
    rw [settleAttestations_eq, if_neg (by simp [ha, hl])]
  rw [hfinal]
  rcases Nat.lt_or_ge k (finishAttested st).s.tasks.length with hk | hk
  · exact key.2 k (Nat.le_of_lt hk) hv
  · refine key.2 (finishAttested st).s.tasks.length (Nat.le_refl _) ?_
    have hsat : SettleAttest.settleAt st k = SettleAttest.settleAt st (finishAttested st).s.tasks.length := by
      unfold SettleAttest.settleAt
      rw [List.take_of_length_le hk, List.take_of_length_le (Nat.le_refl _)]
    rw [← hsat]
    exact hv

/-- info: 'Workflow.SettleHolds.moveOn_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_wait
/-- info: 'Workflow.SettleHolds.settleAttestations_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_holds

end Workflow.SettleHolds
