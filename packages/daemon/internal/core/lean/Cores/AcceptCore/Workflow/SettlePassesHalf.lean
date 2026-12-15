import Cores.Acceptance.Settle.DoneUnattested
import Cores.Acceptance.Settle.StayMoved
import Cores.Acceptance.Settle.OneRound
import Cores.Acceptance.Settle.RejoinKeepsOwed
import Cores.Acceptance.Settle.ReadNotAsked
import Cores.Acceptance.Settle.GateIdentity
import Cores.Acceptance.Settle.MoveOnUnconstrained

/-!
# The planted settles of 2d2fd4e2 fail `settle_passes` itself

2d2fd4e2 claimed that each planted first pass meets both `settle_moves` and `settle_passes`. The head's negations
(`Cores/Acceptance/Settle/*.lean`) prove `¬ SettleMovesFor (patched bad out)`, the registered `settle_moves`, and
`¬ AttestationsSettled bad out`, which is `settle_passes`' first conjunct at the one output `out`; `settle_passes`
asks for some first pass `A`, so that alone does not refute it. This module proves
`¬ SettlePassesFor (settleWith (patched bad out))`, the registered `settle_passes` (head `Acceptance.Settle.Common`,
checked word for word by its `settlePassesFor_copy`), for each planted settle the head re-planted: every first pass `A`
the statement allows is pinned where the planted one differs, and the later passes keep that difference.

`later_task`, `later_at` and `later_same` are the later passes' frame: the run end keeps the tasks, a release enters
only a task held at its retro and keeps every task's place, and the join pass changes only `JoinUnqueued`.
-/

namespace AccCoreWf.SettlePassesHalf

open Workflow SettleFrame SettleAttest SettleRules SettleKeeps SettlePasses Workflow.Acceptance.Settle

/-! ## The later passes' frame -/

theorem joinedTask_eq (t : Task) :
    (joinedTask t).state = t.state ∧ (joinedTask t).«at» = t.«at» ∧ (joinedTask t).wait = t.wait := by
  unfold joinedTask
  split <;> exact ⟨rfl, rfl, rfl⟩

theorem getD_map_joined (l : List Task) (k : Nat) :
    (l.map joinedTask).getD k default = joinedTask (l.getD k default) := by
  simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
  cases h : l[k]? with
  | none => exact (by decide : (default : Task) = joinedTask default)
  | some t => rfl

theorem releaseOne_other {X Y : Stepping} {j k : Nat} (h : ReleaseOne j X Y) (hjk : j ≠ k) :
    Y.s.tasks.getD k default = X.s.tasks.getD k default := by
  obtain ⟨h1, h2, h3⟩ := h
  by_cases hH : HeldAtRetro (X.s.tasks.getD j default)
  · cases hr : (retroHoldOf X.s (X.s.tasks.getD j default)).2
    · obtain ⟨T, hT⟩ := entry_tasks (h3 hH hr).2.2
      rw [hT]
      exact getD_set_other (Ne.symm hjk)
    · obtain ⟨T, hT⟩ := entry_tasks (h2 hH hr).2
      rw [hT]
      exact getD_set_other (Ne.symm hjk)
  · rw [h1 hH]

/-- A release pass keeps a task that is not held at its retro. -/
theorem released_task {B C : Stepping} (hC : HeldReleased B C) {k : Nat}
    (hn : ¬ HeldAtRetro (B.s.tasks.getD k default)) : C.s.tasks.getD k default = B.s.tasks.getD k default := by
  obtain ⟨-, h1, h2⟩ := hC
  by_cases hc : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · rw [h1 hc]
  · simp only [not_or, Bool.not_eq_true] at hc
    obtain ⟨X, hX0, hXn, hXr⟩ := h2 hc.1 hc.2.1 hc.2.2
    have key : ∀ j, j ≤ B.s.tasks.length → (X j).s.tasks.getD k default = B.s.tasks.getD k default := by
      intro j
      induction j with
      | zero => intro _; rw [hX0]
      | succ j ih =>
        intro hj
        have hXj := ih (by omega)
        by_cases hjk : j = k
        · subst hjk
          have hn' : ¬ HeldAtRetro ((X j).s.tasks.getD j default) := by rw [hXj]; exact hn
          rw [(hXr j (by omega)).1 hn', hXj]
        · rw [releaseOne_other (hXr j (by omega)) hjk, hXj]
    rw [← hXn]
    exact key _ (Nat.le_refl _)

/-- A release pass keeps every task's place. -/
theorem released_at {B C : Stepping} (hC : HeldReleased B C) (k : Nat) :
    (C.s.tasks.getD k default).«at» = (B.s.tasks.getD k default).«at» := by
  obtain ⟨-, h1, h2⟩ := hC
  by_cases hc : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · rw [h1 hc]
  · simp only [not_or, Bool.not_eq_true] at hc
    obtain ⟨X, hX0, hXn, hXr⟩ := h2 hc.1 hc.2.1 hc.2.2
    have key : ∀ j, j ≤ B.s.tasks.length →
        ((X j).s.tasks.getD k default).«at» = (B.s.tasks.getD k default).«at» := by
      intro j
      induction j with
      | zero => intro _; rw [hX0]
      | succ j ih =>
        intro hj
        have hXj := ih (by omega)
        have hR := hXr j (by omega)
        by_cases hjk : j = k
        · subst hjk
          rw [← hXj]
          obtain ⟨h1', h2', h3'⟩ := hR
          by_cases hH : HeldAtRetro ((X j).s.tasks.getD j default)
          · have hlen : j < (X j).s.tasks.length := by
              rcases Nat.lt_or_ge j (X j).s.tasks.length with hlt | hge
              · exact hlt
              · have hd : (X j).s.tasks.getD j default = default := by
                  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]
                rw [hd] at hH
                exact absurd hH (by decide)
            cases hr : (retroHoldOf (X j).s ((X j).s.tasks.getD j default)).2
            · have he := entry_task_at (h3' hH hr).2.2 hlen
              exact he
            · have he := entry_task_at (h2' hH hr).2 hlen
              exact he
          · rw [h1' hH]
        · rw [releaseOne_other hR hjk, hXj]
    rw [← hXn]
    exact key _ (Nat.le_refl _)

/-- Where no task is held at its retro, the release pass changes nothing. -/
theorem later_same {B C : Stepping} (hC : HeldReleased B C)
    (hn : ∀ k, k < B.s.tasks.length → ¬ HeldAtRetro (B.s.tasks.getD k default)) : C = B := by
  obtain ⟨-, h1, h2⟩ := hC
  by_cases hc : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · exact h1 hc
  · simp only [not_or, Bool.not_eq_true] at hc
    obtain ⟨X, hX0, hXn, hXr⟩ := h2 hc.1 hc.2.1 hc.2.2
    have key : ∀ j, j ≤ B.s.tasks.length → X j = B := by
      intro j
      induction j with
      | zero => intro _; exact hX0
      | succ j ih =>
        intro hj
        have hXj := ih (by omega)
        rw [(hXr j (by omega)).1 (by rw [hXj]; exact hn j (by omega)), hXj]
    rw [← hXn]
    exact key _ (Nat.le_refl _)

theorem lingers_C {st A B C : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) : C.s.lingers = false := by
  have hBl : B.s.lingers = A.s.lingers := by rw [hB]
  rw [hC.1.2.2.2.1, hBl, hK.2.2.2.1, hl]

/-- After the later passes, a task the first pass left not held at its retro is that task, joined again or not. -/
theorem later_task {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D) {k : Nat}
    (hn : ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.s.tasks.getD k default = joinedTask (A.s.tasks.getD k default) := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hCk := released_task hC (k := k) (by rw [hBt]; exact hn)
  rw [hD.2 (lingers_C hK hl hB hC)]
  show (C.s.tasks.map joinedTask).getD k default = _
  rw [getD_map_joined, hCk, hBt]

/-- After the later passes, every task stands where the first pass left it. -/
theorem later_at {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D) (k : Nat) :
    (D.s.tasks.getD k default).«at» = (A.s.tasks.getD k default).«at» := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  rw [hD.2 (lingers_C hK hl hB hC)]
  show ((C.s.tasks.map joinedTask).getD k default).«at» = _
  rw [getD_map_joined, (joinedTask_eq _).2.1, released_at hC k, hBt]

/-- Where nothing is held at its retro, the later passes' effects and owed tasks are the run end's after the first
pass's, then the carried joins. -/
theorem later_effects {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D)
    (hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.effects = A.effects ++ (runEnds A.s A.effects none).1 ++ numbered B.s.lastEffect (carriedJoins A.s.tasks) ∧
      D.s.owed = (runEnds A.s A.effects none).2.1 := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hCB : C = B := later_same hC (fun k hk => by rw [hBt] at hk ⊢; exact hn k hk)
  have hCl := lingers_C hK hl hB hC
  rw [hD.2 hCl, hCB]
  rw [hCB] at hCl
  refine ⟨?_, ?_⟩
  · show B.effects ++ numbered B.s.lastEffect (carriedJoins B.s.tasks) = _
    rw [hBt]
    rw [hB]
  · show B.s.owed = _
    rw [hB]

theorem numbered_kinds : ∀ (last : Core.EffectID) (l : List Effect), ∀ f ∈ numbered last l, ∃ g ∈ l, f.kind = g.kind
  | _, [] => fun f hf => by simp [numbered] at hf
  | last, e :: es => fun f hf => by
    simp only [numbered, List.mem_cons] at hf
    rcases hf with rfl | hf
    · exact ⟨e, List.mem_cons_self, rfl⟩
    · obtain ⟨g, hg, hk⟩ := numbered_kinds (last + 1) es f hf
      exact ⟨g, List.mem_cons_of_mem _ hg, hk⟩

theorem carriedJoins_kind (ts : List Task) : ∀ g ∈ carriedJoins ts, g.kind = EffectJoin := by
  intro g hg
  unfold carriedJoins at hg
  obtain ⟨t, -, rfl⟩ := List.mem_map.mp hg
  rfl

theorem runEnds_owed_nil (s : State) (before : List Effect) (p : Option StartPlace) (h : s.owed = []) :
    (runEnds s before p).2.1 = [] := by
  unfold runEnds
  rw [h]
  suffices ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), acc.2.1 = [] →
      (l.foldl (stepRun s before p) acc).2.1 = [] from this _ _ rfl
  intro l
  induction l with
  | nil => intro acc h; exact h
  | cons r l ih =>
    intro acc hacc
    refine ih _ ?_
    unfold stepRun
    split
    · simp [endRun, hacc]
    · exact hacc

/-! ## A first pass the rule pins task by task -/

/-- Where no task of `bad` rejoins or moves on by the rule, every first pass `settle_passes` allows leaves the rounds'
tasks, and the later passes keep the task at `k`; a planted settle that leaves another task there fails
`settle_passes`. -/
theorem passes_left_task (bad out : Stepping) (hbad : bad = { s := bad.s, effects := [], «at» := bad.«at» })
    (ha : bad.s.attests = true) (hl : bad.s.lingers = false) (hN : (bad.s.tasks.map (·.id)).Nodup)
    (hL : ∀ k, k < (finishedTasks bad.s).length →
      ¬ (RejoinsIdle bad.s (bad.s.tasks.getD k default) ∨ RejoinsWaiting bad.s (bad.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn bad.s (bad.s.tasks.getD k default))
    (k : Nat) (hn : ¬ HeldAtRetro ((finishedTasks bad.s).getD k default))
    (hdiff : (joinCarried (releaseHeldRetro (endOverRuns out none))).s.tasks.getD k default ≠
      joinedTask ((finishedTasks bad.s).getD k default)) :
    ¬ SettlePassesFor (settleWith (patched bad out)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h bad.s bad.«at» hN
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, -, -, hr⟩ := hA
  have ht := (chain_left (hr ha hl).2 hL).1
  have hk := later_task hK hl hB hC hD (k := k) (by rw [ht]; exact hn)
  rw [settleWith_patched_at bad out hbad] at hS
  have hs := congrArg (fun p => p.1.tasks.getD k default) hS
  simp only at hs
  rw [hs, hk, ht] at hdiff
  exact hdiff rfl

theorem doneOut_passes :
    ¬ SettlePassesFor (settleWith (patched DoneUnattested.incompleteCase DoneUnattested.doneOut)) :=
  passes_left_task _ _ rfl rfl rfl (by decide) (by decide +kernel) 0 (by decide +kernel) (by decide +kernel)

theorem runOut_passes : ¬ SettlePassesFor (settleWith (patched DoneUnattested.runCase DoneUnattested.runOut)) :=
  passes_left_task _ _ rfl rfl rfl (by decide) (by decide +kernel) 0 (by decide +kernel) (by decide +kernel)

theorem notReadyOut_passes :
    ¬ SettlePassesFor (settleWith (patched StayMoved.notReadyCase StayMoved.notReadyOut)) :=
  passes_left_task _ _ rfl rfl rfl (by decide) (by decide +kernel) 0 (by decide +kernel) (by decide +kernel)

theorem reviewOut_passes : ¬ SettlePassesFor (settleWith (patched StayMoved.reviewCase StayMoved.reviewOut)) :=
  passes_left_task _ _ rfl rfl rfl (by decide) (by decide +kernel) 0 (by decide +kernel) (by decide +kernel)

theorem oneRoundOut_passes : ¬ SettlePassesFor (settleWith (patched OneRound.chainCase OneRound.oneRoundOut)) :=
  passes_left_task _ _ rfl rfl rfl (by decide) (by decide +kernel) 1 (by decide +kernel) (by decide +kernel)

/-! ## A first pass the rule pins by its effects -/

/-- `junkOut` makes `completeCase`'s task done, as the rule does, and adds an open: no first pass `settle_passes`
allows emits an open, nor does a later pass. -/
theorem junkOut_passes :
    ¬ SettlePassesFor (settleWith (patched completeCase MoveOnUnconstrained.junkOut)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h completeCase.s completeCase.«at» (by decide)
  have hbad : completeCase = { s := completeCase.s, effects := [], «at» := completeCase.«at» } := rfl
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, -, -, hr⟩ := hA
  have hL : ∀ k, k < (finishedTasks completeCase.s).length →
      ¬ (RejoinsIdle completeCase.s (completeCase.s.tasks.getD k default) ∨
        RejoinsWaiting completeCase.s (completeCase.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn completeCase.s (completeCase.s.tasks.getD k default) := by decide +kernel
  have hfin : ∀ k, k < (finishedTasks completeCase.s).length →
      ¬ HeldAtRetro ((finishedTasks completeCase.s).getD k default) := by decide +kernel
  obtain ⟨ht, hF⟩ := chain_left (hr rfl rfl).2 hL
  obtain ⟨-, -, -, -, -, l, hl, hall⟩ := hF
  have hAe : A.effects = l := by rw [hl]; rfl
  obtain ⟨hDe, -⟩ := later_effects hK rfl hB hC hD (fun k hk => by rw [ht] at hk ⊢; exact hfin k hk)
  rw [settleWith_patched_at _ _ hbad] at hS
  have hE := congrArg Prod.snd hS
  simp only at hE
  have hOpen : ∃ f ∈ (joinCarried (releaseHeldRetro (endOverRuns MoveOnUnconstrained.junkOut none))).effects,
      f.kind = EffectOpen := by decide +kernel
  rw [hE, hDe, hAe] at hOpen
  obtain ⟨f, hf, hk⟩ := hOpen
  simp only [List.mem_append] at hf
  rcases hf with (hf | hf) | hf
  · rcases hall f hf with h | h <;> rw [hk] at h <;> exact absurd h (by decide)
  · rcases runEnds_kinds _ _ _ f hf with ⟨h, -⟩ | ⟨h, -⟩ <;> rw [hk] at h <;> exact absurd h (by decide)
  · obtain ⟨g, hg, hgk⟩ := numbered_kinds _ _ f hf
    rw [hk, carriedJoins_kind _ g hg] at hgk
    exact absurd hgk (by decide)

/-- At `readCase` the rule asks `x`'s ancestry read; the identity emits nothing, nor does a later pass emit a read. -/
theorem readNotAsked_passes :
    ¬ SettlePassesFor (settleWith (patched ReadNotAsked.readCase ReadNotAsked.readCase)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h ReadNotAsked.readCase.s ReadNotAsked.readCase.«at» (by decide)
  have hbad : ReadNotAsked.readCase =
      { s := ReadNotAsked.readCase.s, effects := [], «at» := ReadNotAsked.readCase.«at» } := rfl
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, hm, -, hr⟩ := hA
  have hL : ∀ k, k < (finishedTasks ReadNotAsked.readCase.s).length →
      ¬ (RejoinsIdle ReadNotAsked.readCase.s (ReadNotAsked.readCase.s.tasks.getD k default) ∨
        RejoinsWaiting ReadNotAsked.readCase.s (ReadNotAsked.readCase.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn ReadNotAsked.readCase.s (ReadNotAsked.readCase.s.tasks.getD k default) := by
    decide +kernel
  have hfin : ∀ k, k < (finishedTasks ReadNotAsked.readCase.s).length →
      ¬ HeldAtRetro ((finishedTasks ReadNotAsked.readCase.s).getD k default) := by decide +kernel
  have ht := (chain_left (hr rfl rfl).2 hL).1
  obtain ⟨f, hf, hfk, -⟩ := ((hr rfl rfl).1 0 (by decide)).2.2.2.2.2.1 (by decide) (by decide +kernel)
  have hfA : f ∈ A.effects := by rw [hm]; exact hf
  obtain ⟨hDe, -⟩ := later_effects hK rfl hB hC hD (fun k hk => by rw [ht] at hk ⊢; exact hfin k hk)
  rw [settleWith_patched_at _ _ hbad] at hS
  have hE := congrArg Prod.snd hS
  simp only at hE
  have hNo : ∀ g ∈ (joinCarried (releaseHeldRetro (endOverRuns ReadNotAsked.readCase none))).effects,
      g.kind ≠ EffectReadInputs := by decide +kernel
  rw [hE, hDe] at hNo
  exact hNo f (List.mem_append_left _ (List.mem_append_left _ hfA)) hfk

/-! ## A first pass the rule pins by its owed tasks -/

/-- Along any chain from `rejoinOwedCase`, `i` is left and `a` rejoins: the tasks the pass leaves. -/
theorem rejoin_tasks (A : Stepping) (h : SettleChain RejoinKeepsOwed.rejoinOwedCase A) :
    A.s.tasks = (finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).set 1
      (Rejoined ((finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).getD 1 default)) := by
  obtain ⟨X, -, -, ht, hend, hs⟩ := h
  have hlen : (finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).length = 2 := by decide +kernel
  rw [hlen] at hend hs
  have h0 := hs 0 (by decide)
  have h1 := hs 1 (by decide)
  unfold SettleStep at h0 h1
  dsimp only at h0 h1
  have hX1 : X 1 = X 0 := h0.2.2 (by decide +kernel) (by decide +kernel)
  have hX2 : X 2 = rejoinedFrom (X 1) 1 := (h1.1 (Or.inl (by decide +kernel))).1 (by decide +kernel)
  rw [← hend, hX2, hX1]
  unfold rejoinedFrom
  dsimp only
  rw [ht]

/-- `keepOut` rejoins `a` but keeps its owed task: every first pass `settle_passes` allows moots it, and no later pass
owes it again. -/
theorem keepOut_passes :
    ¬ SettlePassesFor (settleWith (patched RejoinKeepsOwed.rejoinOwedCase RejoinKeepsOwed.keepOut)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ :=
    h RejoinKeepsOwed.rejoinOwedCase.s RejoinKeepsOwed.rejoinOwedCase.«at» (by decide)
  have hbad : RejoinKeepsOwed.rejoinOwedCase =
      { s := RejoinKeepsOwed.rejoinOwedCase.s, effects := [], «at» := RejoinKeepsOwed.rejoinOwedCase.«at» } := rfl
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, -, -, hr⟩ := hA
  have hc := (hr rfl rfl).2
  have hown := RejoinKeepsOwed.chain_moots A hc
  have ht := rejoin_tasks A hc
  have hfin : ∀ k, k < ((finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).set 1
      (Rejoined ((finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).getD 1 default))).length →
      ¬ HeldAtRetro (((finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).set 1
        (Rejoined ((finishedTasks RejoinKeepsOwed.rejoinOwedCase.s).getD 1 default))).getD k default) := by
    decide +kernel
  obtain ⟨-, hDo⟩ := later_effects hK rfl hB hC hD (fun k hk => by rw [ht] at hk ⊢; exact hfin k hk)
  rw [runEnds_owed_nil _ _ _ hown] at hDo
  rw [settleWith_patched_at _ _ hbad] at hS
  have hO := congrArg (fun p => p.1.owed) hS
  simp only at hO
  have hne : (joinCarried (releaseHeldRetro (endOverRuns RejoinKeepsOwed.keepOut none))).s.owed ≠ [] := by
    decide +kernel
  rw [hO, hDo] at hne
  exact hne rfl

/-! ## A first pass the rule pins by a task's place or wait -/

/-- A planted settle whose task `k` stands at another place than every first pass `settle_passes` allows leaves it
fails `settle_passes`. -/
theorem passes_at (bad out : Stepping) (hbad : bad = { s := bad.s, effects := [], «at» := bad.«at» })
    (ha : bad.s.attests = true) (hl : bad.s.lingers = false) (hN : (bad.s.tasks.map (·.id)).Nodup)
    (k : Nat) (p : Int64) (hp : ∀ A, SettleChain bad A → (A.s.tasks.getD k default).«at» = p)
    (hdiff : ((joinCarried (releaseHeldRetro (endOverRuns out none))).s.tasks.getD k default).«at» ≠ p) :
    ¬ SettlePassesFor (settleWith (patched bad out)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h bad.s bad.«at» hN
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, -, -, hr⟩ := hA
  have hAp := hp A (hr ha hl).2
  have hk := later_at hK hl hB hC hD k
  rw [settleWith_patched_at bad out hbad] at hS
  have hs := congrArg (fun q => (q.1.tasks.getD k default).«at») hS
  simp only at hs
  rw [hs, hk, hAp] at hdiff
  exact hdiff rfl

theorem gateIdentity_passes :
    ¬ SettlePassesFor (settleWith (patched GateIdentity.openGateCase GateIdentity.openGateCase)) :=
  passes_at _ _ rfl rfl rfl (by decide) 0 2 GateIdentity.chain_moves_through_gate (by decide +kernel)

theorem stayOut_passes :
    ¬ SettlePassesFor (settleWith (patched MoveOnUnconstrained.enterCase MoveOnUnconstrained.stayOut)) :=
  passes_at _ _ rfl rfl rfl (by decide) 0 2 MoveOnUnconstrained.chain_enters (by decide +kernel)

theorem stopOut_passes :
    ¬ SettlePassesFor (settleWith (patched MoveOnUnconstrained.enterCase MoveOnUnconstrained.stopOut)) :=
  passes_at _ _ rfl rfl rfl (by decide) 0 2 MoveOnUnconstrained.chain_enters (by decide +kernel)

/-- Along any chain from `twoCase`, `y` moves past its last place: it waits for nothing and stands passed or done, so
it is not held at its retro. -/
theorem chain_second (A : Stepping) (h : SettleChain MoveOnUnconstrained.twoCase A) :
    (A.s.tasks.getD 1 default).wait = "" ∧ ¬ HeldAtRetro (A.s.tasks.getD 1 default) := by
  obtain ⟨X, -, -, ht, hend, hs⟩ := h
  have hlen : (finishedTasks MoveOnUnconstrained.twoCase.s).length = 2 := by decide +kernel
  rw [hlen] at hend hs
  have h1 := hs 1 (by decide)
  unfold SettleStep at h1
  dsimp only at h1
  have hm := h1.2.1 MoveOnUnconstrained.firstOnly_facts.1
  unfold MovedStep at hm
  dsimp only at hm
  obtain ⟨B, hBF, hB, hMF⟩ := hm.1 (Or.inl MoveOnUnconstrained.firstOnly_facts.2.1)
  have hX1 : (X 1).s.tasks.length = 2 := by
    have h0 := hs 0 (by decide)
    unfold SettleStep at h0
    dsimp only at h0
    have hm0 := h0.2.1 (by decide +kernel)
    unfold MovedStep at hm0
    dsimp only at hm0
    obtain ⟨B0, hB0F, hB0, hMF0⟩ := hm0.1 (Or.inl (by decide +kernel))
    have hk0 : 0 < B0.s.tasks.length := by
      rw [length_of_frame hB0F, ht]; decide +kernel
    unfold MovesFrom at hMF0
    dsimp only at hMF0
    rw [hB0] at hMF0
    rw [(hMF0.1 (by decide +kernel)).1, List.length_set, length_of_frame hB0F, ht]
    decide +kernel
  have hk : 1 < B.s.tasks.length := by rw [length_of_frame hBF, hX1]; decide
  rw [← hend]
  refine ⟨(movesFrom_task hMF hB hk).1 (by decide +kernel), fun hh => ?_⟩
  rcases movesFrom_last_state hMF hB hk (by decide +kernel) with h | h
  · exact absurd (h.symm.trans hh.2.1) (by decide)
  · exact absurd (h.symm.trans hh.2.1) (by decide)

/-- `firstOnlyOut` leaves `y` waiting for attestation: every first pass `settle_passes` allows moves it past its last
place, and the later passes keep its wait. -/
theorem firstOnlyOut_passes :
    ¬ SettlePassesFor (settleWith (patched MoveOnUnconstrained.twoCase MoveOnUnconstrained.firstOnlyOut)) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ :=
    h MoveOnUnconstrained.twoCase.s MoveOnUnconstrained.twoCase.«at» (by decide)
  have hbad : MoveOnUnconstrained.twoCase =
      { s := MoveOnUnconstrained.twoCase.s, effects := [], «at» := MoveOnUnconstrained.twoCase.«at» } := rfl
  rw [← hbad] at hA
  obtain ⟨hK, -, -, -, -, m, -, -, hr⟩ := hA
  obtain ⟨hw, hn⟩ := chain_second A (hr rfl rfl).2
  have hk := later_task hK rfl hB hC hD hn
  rw [settleWith_patched_at _ _ hbad] at hS
  have hs := congrArg (fun p => (p.1.tasks.getD 1 default).wait) hS
  simp only at hs
  have hp : ((joinCarried (releaseHeldRetro (endOverRuns MoveOnUnconstrained.firstOnlyOut none))).s.tasks.getD 1
      default).wait = WaitAttestation := by decide +kernel
  rw [hs, hk, (joinedTask_eq _).2.2, hw] at hp
  exact absurd hp (by decide)

/-- Controls: the copy's `Settle` meets `settle_passes` (the head's `settlePassesFor_copy`), and at each input above the
copy's later passes leave the very task, place, wait, owed tasks and effects that the refutations read from the rule,
so each distinguishing condition fails for the copy. -/
theorem copy_controls :
    SettlePassesFor settle ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations DoneUnattested.incompleteCase) none))).s.tasks.getD
      0 default = joinedTask ((finishedTasks DoneUnattested.incompleteCase.s).getD 0 default) ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations DoneUnattested.runCase) none))).s.tasks.getD
      0 default = joinedTask ((finishedTasks DoneUnattested.runCase.s).getD 0 default) ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations StayMoved.notReadyCase) none))).s.tasks.getD
      0 default = joinedTask ((finishedTasks StayMoved.notReadyCase.s).getD 0 default) ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations StayMoved.reviewCase) none))).s.tasks.getD
      0 default = joinedTask ((finishedTasks StayMoved.reviewCase.s).getD 0 default) ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations OneRound.chainCase) none))).s.tasks.getD
      1 default = joinedTask ((finishedTasks OneRound.chainCase.s).getD 1 default) ∧
    (∀ f ∈ (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations completeCase) none))).effects,
      f.kind ≠ EffectOpen) ∧
    (∃ f ∈ (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations ReadNotAsked.readCase) none))).effects,
      f.kind = EffectReadInputs) ∧
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations RejoinKeepsOwed.rejoinOwedCase) none))).s.owed =
      [] ∧
    ((joinCarried (releaseHeldRetro (endOverRuns (settleAttestations GateIdentity.openGateCase) none))).s.tasks.getD
      0 default).«at» = 2 ∧
    ((joinCarried (releaseHeldRetro (endOverRuns (settleAttestations MoveOnUnconstrained.enterCase) none))).s.tasks.getD
      0 default).«at» = 2 ∧
    ((joinCarried (releaseHeldRetro (endOverRuns (settleAttestations MoveOnUnconstrained.twoCase) none))).s.tasks.getD
      1 default).wait = "" :=
  ⟨settlePassesFor_copy, by decide +kernel⟩

/-- info: 'AccCoreWf.SettlePassesHalf.copy_controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_controls
/-- info: 'AccCoreWf.SettlePassesHalf.doneOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doneOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.runOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.notReadyOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notReadyOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.reviewOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.oneRoundOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oneRoundOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.junkOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms junkOut_passes
/--
info: 'AccCoreWf.SettlePassesHalf.readNotAsked_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readNotAsked_passes
/-- info: 'AccCoreWf.SettlePassesHalf.keepOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepOut_passes
/--
info: 'AccCoreWf.SettlePassesHalf.gateIdentity_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gateIdentity_passes
/-- info: 'AccCoreWf.SettlePassesHalf.stayOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stayOut_passes
/-- info: 'AccCoreWf.SettlePassesHalf.stopOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopOut_passes
/--
info: 'AccCoreWf.SettlePassesHalf.firstOnlyOut_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms firstOnlyOut_passes

end AccCoreWf.SettlePassesHalf
