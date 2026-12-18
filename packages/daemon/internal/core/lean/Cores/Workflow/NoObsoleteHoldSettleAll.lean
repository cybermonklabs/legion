import Cores.Workflow.NoObsoleteHoldSettle
import Cores.Workflow.NoObsoleteHoldSettleAllLow

/-!
# No obsolete hold: what a `Settle` leaves, with no exclusion (`SettleLeavesAll`)

`settle_leaves_all` proves `NoObsoleteHold.SettleLeavesAll` (`NoObsoleteHoldCompose.lean`): after a `Settle` from a
state that meets the loader's contract, to a state that meets it, every task the core holds but one waiting for its
agent has a reason the spec names. The one exclusion of `settle_leaves` (`Unsettled`) stood only because the attestation
settle made one pass; LEGION decided at 2026-12-18 01:41Z that it repeats its pass until a pass changes nothing, and
`SettleFixpoint.settle_fixpoint` proves the settle's result `A` a fixpoint of the pass. Three steps remove the exclusion:

- At the fixpoint (`fix_settleAt`, `fix_rule`): every stepping of the pass's loop is `A` itself, so the rule of the pass
  (`AttestRule`) reads `A`, its gate reads `A`'s gate (`fix_gate`), and the pass emits nothing. So no passed task of `A`
  has its attestation complete (`fix_no_finish`: the pass would make it done), none rejoins (`fix_no_rejoin`: the pass
  would ask its join), and none moves on (`fix_no_move`: the pass would end its step).
- From `A` to the settle's output (`tail_back`): the passes after the attestation settle (`endOverRuns`, `joinCarried`,
  `returnLacking`) only lower tasks (`Lower`), and a task the output holds passed or waiting for its attestation is
  `A`'s at its index with its rows. Each reader the exclusion read holds on `A` where it holds on the output
  (`NoObsoleteHoldSettleAllLow.lean`).
- So the three cases of `Unsettled` contradict the fixpoint, and `settle_leaves`' case analysis leaves a reason for
  every held task.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest

namespace SettleAll

open LackingOnce RejoinMono

set_option linter.unusedSimpArgs false

/-! ## At the fixpoint of the pass -/

section Fix

open SettleFrame SettleStill SettleFixpoint

/-- At a fixpoint of the pass, every stepping the pass's loop holds is the fixpoint itself: no step of the pass changes
anything. (`SettleFixpoint.settle_pass_quiet`'s reading of a quiet pass, kept whole.) -/
theorem fix_settleAt (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) : ∀ k, k ≤ (finishAttested x).s.tasks.length → settleAt x k = x := by
  have hq : SettleRepeat.PassQuiet x := quiet_of_eq hfix
  have hL := settle_loop x hN ha
  generalize hn : (finishAttested x).s.tasks.length = n at hL
  have hX : settlePass x = settleAt x n := hL.2.2.2.2.1
  have hsteps : ∀ k, k < n → SettleStep x k (settleAt x k) (settleAt x (k + 1)) := hL.2.2.2.2.2.1
  have hgood : ∀ k, k < n → SettleAttest.Good x k (settlePass x) := fun k hk => hL.2.2.2.1 k hk
  obtain ⟨hqe, hqd⟩ := hq
  obtain ⟨m, hm, -⟩ := (settled_pass x hN).2.2.2
  have hm0 : m = [] := by
    rw [hm, List.length_append] at hqe
    exact List.eq_nil_of_length_eq_zero (by omega)
  have hxe : (settlePass x).effects = x.effects := by rw [hm, hm0, List.append_nil]
  have hlen' : ∀ k, k ≤ n → Ext (settleAt x k) (settlePass x) := fun k hk => by
    rw [hX]; exact ext_settleAt x hk (by rw [hn]; exact Nat.le_refl _)
  have hlen : ∀ k, k ≤ n → (settleAt x k).effects.length ≤ x.effects.length := fun k hk => by
    rw [← hxe]; exact (hlen' k hk).le
  have hnorej : ∀ k, k < n → (RejoinsIdle x.s (x.s.tasks.getD k default) ∨
      RejoinsWaiting x.s (x.s.tasks.getD k default)) →
      (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = false := by
    intro k hk hr
    cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2
    · rfl
    · obtain ⟨-, l, hl', f, hf, -⟩ := (hgood k hk).1 hr hok
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
  have hnomove : ∀ k, k < n → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
      GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k := by
    intro k hk hmv
    by_cases hc : ¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k
    · obtain ⟨⟨l, hl', f, hf, -⟩, -⟩ := ((hgood k hk).2 hmv).1 hc
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
    · simp only [not_or, Decidable.not_not] at hc
      exact ⟨hc.1, hc.2⟩
  have hstep : ∀ k, k < n → settleAt x (k + 1) = settleAt x k ∨
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
        settleAt x (k + 1) = waitAttestation (gateRead (settleAt x k) k) k) := by
    intro k hk
    have hs := hsteps k hk
    unfold SettleStep at hs
    dsimp only at hs
    by_cases hr : RejoinsIdle x.s (x.s.tasks.getD k default) ∨ RejoinsWaiting x.s (x.s.tasks.getD k default)
    · exact Or.inl ((hs.1 hr).2 (hnorej k hk hr))
    · by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
      · have hms := hs.2.1 hmv
        unfold MovedStep at hms
        dsimp only at hms
        obtain ⟨hgr, hgo⟩ := hnomove k hk hmv
        exact Or.inr ⟨hmv, (hms.2 hgr hgo).2.2.2⟩
      · exact Or.inl (hs.2.2 hr hmv)
  have hcount_step : ∀ k, k < n → doneCount (settleAt x k).s.tasks ≤ doneCount (settleAt x (k + 1)).s.tasks := by
    intro k hk
    rcases hstep k hk with h | ⟨-, h⟩
    · rw [h]; exact Nat.le_refl _
    · rw [h]; exact (held_mono _ k).2.1
  have hcount : ∀ i j, i ≤ j → j ≤ n → doneCount (settleAt x i).s.tasks ≤ doneCount (settleAt x j).s.tasks := by
    intro i j hij hj
    induction j with
    | zero => rw [Nat.le_zero.mp hij]; exact Nat.le_refl _
    | succ j ih =>
      rcases Nat.lt_or_eq_of_le hij with h | h
      · exact Nat.le_trans (ih (by omega) (by omega)) (hcount_step j (by omega))
      · rw [h]; exact Nat.le_refl _
  have hpc : doneCount (settlePass x).s.tasks = doneCount x.s.tasks := by
    rw [← doneTasks_eq, ← doneTasks_eq]; exact hqd
  intro k hk
  induction k with
  | zero =>
    rw [settleAt_zero, finishAttested_eq]
    refine roundsWritten_frozen _ x ?_ ?_
    · rw [← finishAttested_eq, ← settleAt_zero]; exact hlen 0 (Nat.zero_le _)
    · rw [← finishAttested_eq, ← settleAt_zero, ← hpc, hX]
      exact hcount 0 n (Nat.zero_le _) (Nat.le_refl n)
  | succ k ih =>
    have hx := ih (by omega)
    rcases hstep k (by omega) with h | ⟨hmv, h⟩
    · rw [h, hx]
    · rw [hx] at h
      have hY := held_mono x k
      rw [← h] at hY
      obtain ⟨-, -, hRY, hRc⟩ := hY
      have hYe : (settleAt x (k + 1)).effects.length ≤ x.effects.length := hlen (k + 1) hk
      have hYc : doneCount (settleAt x (k + 1)).s.tasks ≤ doneCount x.s.tasks := by
        rw [← hpc, hX]; exact hcount (k + 1) n hk (Nat.le_refl n)
      have hR : roundsWritten (x.s.tasks.length + 1) x = x :=
        roundsWritten_frozen _ x (Nat.le_trans hRY.le hYe) (Nat.le_trans hRc hYc)
      have hG : gateRead x k = queueAttestationRead x x.s (x.s.tasks.getD k default) := by
        unfold gateRead
        dsimp only
        rw [hR]
      have hQ := quiet_queue x x.s (x.s.tasks.getD k default)
      have hQY : Ext (queueAttestationRead x x.s (x.s.tasks.getD k default)) (settleAt x (k + 1)) := by
        rw [h, hG]; exact (frame_waitAttestation _ k).1.2.2.2
      have hQx : queueAttestationRead x x.s (x.s.tasks.getD k default) = x := hQ.eq (Nat.le_trans hQY.le hYe)
      rw [h, hG, hQx]
      exact waitAttestation_waiting x k hmv.1.2.1

/-- At a fixpoint, the gate read at a task's move is the fixpoint's own gate of that task. -/
theorem fix_gate (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) {j : Nat} (hj : j < x.s.tasks.length) :
    GateOpensAt (settleAt x j) j ↔ GateOpen x.s (x.s.tasks.getD j default) := by
  have hall := fix_settleAt x hN ha hfix
  have h0 : finishAttested x = x := by rw [← settleAt_zero]; exact hall 0 (Nat.zero_le _)
  rw [hall j (by rw [h0]; omega)]
  unfold GateOpensAt
  rw [h0]

/-- At a fixpoint, the rule of the pass holds of every task with the fixpoint's own tasks and no effect. -/
theorem fix_rule (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) : ∀ j, j < x.s.tasks.length → AttestRule x j (x.s.tasks.getD j default) [] := by
  obtain ⟨m, hm, hr⟩ := settle_rule x hN ha
  rw [hfix] at hm hr
  have hm0 : m = [] := by
    have := congrArg List.length hm
    rw [List.length_append] at this
    exact List.eq_nil_of_length_eq_zero (by omega)
  subst hm0
  exact hr

/-- At a fixpoint, no passed task has its attestation complete: the pass would make it done. -/
theorem fix_no_finish (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) {j : Nat} (hj : j < x.s.tasks.length) {T : Task} (hT : x.s.tasks.getD j default = T)
    (hp : T.state = TaskPassed) (hc : AttestationComplete x.s T) : False := by
  subst hT
  have h := (fix_rule x hN ha hfix j hj).1 hp hc
  have hs := congrArg Task.state h
  rw [hp] at hs
  exact absurd hs (by show TaskPassed ≠ TaskDone; decide)

/-- At a fixpoint, no task rejoins whose first attesting place is on its line: the pass would ask its join. -/
theorem fix_no_rejoin (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) {j : Nat} (hj : j < x.s.tasks.length) {T : Task} (hT : x.s.tasks.getD j default = T)
    (hr : RejoinsIdle x.s T ∨ RejoinsWaiting x.s T) (hok : (stepAt T (firstAttesting T)).2 = true) : False := by
  subst hT
  obtain ⟨-, f, hf, -⟩ := (fix_rule x hN ha hfix j hj).2.1 hr hok
  exact absurd hf (List.not_mem_nil)

/-- At a fixpoint, no task moves on where its gate is not read or opens: the pass would end its step. -/
theorem fix_no_move (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hfix : settlePass x = x) {j : Nat} (hj : j < x.s.tasks.length) {T : Task} (hT : x.s.tasks.getD j default = T)
    (hm : SettleAttest.MovesOn x.s T) (hg : ¬ GateRead T ∨ GateOpen x.s T) : False := by
  have hg' : ¬ GateRead (x.s.tasks.getD j default) ∨ GateOpensAt (settleAt x j) j := by
    rw [fix_gate x hN ha hfix hj, hT]
    exact hg
  subst hT
  obtain ⟨⟨f, hf, -⟩, -⟩ := (fix_rule x hN ha hfix j hj).2.2.1 hm hg'
  exact absurd hf (List.not_mem_nil)

end Fix

/-! ## From the settle's output back to the fixpoint -/

/-- The run end keeps the tasks, the rows, the plan and the evidence. -/
theorem endOverRuns_keeps (A : Stepping) :
    (endOverRuns A none).s.tasks = A.s.tasks ∧ (endOverRuns A none).s.rows = A.s.rows ∧
      (endOverRuns A none).s.attests = A.s.attests ∧ (endOverRuns A none).s.evidence = A.s.evidence := by
  have h := SettleRules.runsEnded_endOverRuns A none
  unfold SettleRules.RunsEnded at h
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl⟩

/-- The carried joins keep the rows, the plan and the evidence, and write each task as `joinedTask` does. -/
theorem joinCarried_keeps (C : Stepping) :
    (joinCarried C).s.tasks = C.s.tasks.map SettleKeeps.joinedTask ∧ (joinCarried C).s.rows = C.s.rows ∧
      (joinCarried C).s.attests = C.s.attests ∧ (joinCarried C).s.evidence = C.s.evidence := by
  have h := SettleKeeps.joinedAgain_joinCarried C
  unfold SettleKeeps.JoinedAgain at h
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl⟩

/-- A carried join leaves a task as it was, or clears the mark of a running task waiting for its join. -/
theorem joinedTask_cases (u : Task) :
    SettleKeeps.joinedTask u = u ∨
      (u.state = TaskRunning ∧ u.wait = WaitJoin ∧ SettleKeeps.joinedTask u = { u with joinUnqueued := false }) := by
  unfold SettleKeeps.joinedTask
  split
  · rename_i h
    exact Or.inr ⟨h.1, h.2.1, rfl⟩
  · exact Or.inl rfl

/-- The carried joins lower the tasks they write. -/
theorem lowerLe_joined (l : List Task) : LowerLe l (l.map SettleKeeps.joinedTask) := by
  refine ⟨by simp, fun i => ?_⟩
  by_cases hi : i < l.length
  · rw [getD_map_task l _ hi]
    rcases joinedTask_cases (l.getD i default) with h | ⟨hs, -, h⟩
    · exact Or.inl h
    · right
      rw [h]
      exact ⟨rfl, rfl, rfl, rfl, stepsPassed_of_state hs⟩
  · left
    have h1 : (l.map SettleKeeps.joinedTask).length ≤ i := by simp; omega
    rw [SettleStill.getD_out h1, SettleStill.getD_out (by omega)]

/-- The search for a returned task's start keeps the rows. -/
theorem rowsOf_markAgentWait {other : String} {p q : Stepping} (h : RowsOf other p q) (e : List Effect) (n : Nat)
    (id : String) (why : FailedInput) : RowsOf other p (markAgentWait { q with effects := e } n id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq { q with effects := e } n id why
  rw [hws]
  exact h

/-- The return of the task `id` keeps the rows of every other task. -/
theorem returnMoved_rows (p : Stepping) (id : String) (why : FailedInput) (hid : id ∈ p.s.tasks.map (·.id))
    {other : String} (hne : id ≠ other) : RowsOf other p (returnMoved p id why) := by
  obtain ⟨hlt, hmid⟩ := Rows.taskIndex_mem hid
  have hidB : (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id = (returnedInput p.s id).id := rfl
  have hti : (taskIndex p.s.tasks (returnedInput p.s id).id).1 = (taskIndex p.s.tasks id).1 :=
    Rows.taskIndex_getD_self p.s.tasks id
  obtain ⟨-, -, -, hE⟩ := enters (B := p) hidB hti hlt true default "" default
  have hrid : (returnedInput p.s id).id = id := hmid
  have hR : RowsOf other p (enter { p with s.tasks := p.s.tasks.set (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
      (returnedInput p.s id) true default "" default) := by
    rcases entry_rows hE with h | ⟨row, hrt, h⟩
    · exact RowsOf.of_eq h
    · exact RowsOf.put h (by rw [hrt, hrid]; exact hne)
  unfold returnMoved putTask
  exact rowsOf_markAgentWait hR _ _ _ _

/-- With distinct ids, two tasks of a list with one id are one task. -/
theorem eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {u v : Task} (hu : u ∈ l) (hv : v ∈ l)
    (h : u.id = v.id) : u = v := by
  obtain ⟨i, hi, hiu⟩ := List.getElem_of_mem hu
  obtain ⟨k, hk, hkv⟩ := List.getElem_of_mem hv
  have gu : l.getD i default = u := by simp [List.getD_eq_getElem?_getD, hi, hiu]
  have gv : l.getD k default = v := by simp [List.getD_eq_getElem?_getD, hk, hkv]
  have e1 := SettleFrame.taskIndex_nodup hN hi
  have e2 := SettleFrame.taskIndex_nodup hN hk
  rw [gu, h, ← gv, e2] at e1
  have hik : k = i := (Prod.mk.inj e1).1
  rw [← gu, ← gv, hik]

/-- The return pass keeps the rows of a task it neither returns nor rejoins. -/
theorem returnLacking_rows (C : Stepping) (hN : (C.s.tasks.map (·.id)).Nodup) {T : Task} (hT : T ∈ C.s.tasks)
    (hr : returnsLacking C.s T = false) (hq : rejoinsUnread C.s T = false) :
    RowsOf T.id C (returnLacking C) := by
  rw [returnLacking_eq]
  split
  · exact RowsOf.refl _ _
  · refine (forIn_invariant_mem C.s.tasks C _ (fun p => SettleLeave.PassKept C.s p.s ∧ RowsOf T.id C p)
      ⟨SettleLeave.PassKept.refl _, RowsOf.refl _ _⟩ ?_).2
    intro t ht p hp
    show SettleLeave.PassKept C.s (lackingStep C.s t p).s ∧ RowsOf T.id C (lackingStep C.s t p)
    have hid : t.id ∈ p.s.tasks.map (·.id) := by
      rw [SettleLeave.ids_of_erase hp.1.tasks]
      exact List.mem_map_of_mem ht
    refine ⟨hp.1.trans (SettleLeave.lackingStep_kept C.s t p hid), ?_⟩
    by_cases htT : t.id = T.id
    · have he : t = T := eq_of_id hN ht hT htT
      have hs : lackingStep C.s t p = p := by
        rw [he]
        unfold lackingStep
        simp only [hr, hq, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      rw [hs]
      exact hp.2
    · refine hp.2.trans ?_
      unfold lackingStep
      split
      · exact returnMoved_rows p t.id _ hid htT
      · split
        · exact RowsOf.of_eq (rows_rejoin p _)
        · exact RowsOf.refl _ _

/-- What the settle's output holds of a task it leaves passed or waiting for its attestation: the task is the attestation
settle's own at its index; the output is that state with some tasks lowered, the plan and the evidence kept; and the
task's step row is kept. -/
theorem tail_back (A : Stepping) (hz : HoldContract (returnLacking (joinCarried (endOverRuns A none))).s) (t : Task)
    (ht : t ∈ (returnLacking (joinCarried (endOverRuns A none))).s.tasks)
    (hs : t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation) :
    ∃ j, j < A.s.tasks.length ∧ A.s.tasks.getD j default = t ∧
      Lower A.s (returnLacking (joinCarried (endOverRuns A none))).s ∧
      stepRow (returnLacking (joinCarried (endOverRuns A none))).s t = stepRow A.s t := by
  obtain ⟨hEt, hEr, hEa, hEe⟩ := endOverRuns_keeps A
  obtain ⟨hCt, hCr, hCa, hCe⟩ := joinCarried_keeps (endOverRuns A none)
  rw [hEt] at hCt
  rw [hEr] at hCr
  rw [hEa] at hCa
  rw [hEe] at hCe
  generalize joinCarried (endOverRuns A none) = C at hCt hCr hCa hCe hz ht ⊢
  have hK := SettleLeave.returnLacking_kept C
  have hc : Rows.Contract C.s := SettleLeave.contract_of hz hK.tasks
  have hL := lacking_low C hc
  have hNC : (C.s.tasks.map (·.id)).Nodup := by rw [← SettleLeave.ids_of_erase hK.tasks]; exact hz.ids
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking C).s.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  have hjC : j < C.s.tasks.length := by rw [← SettleLeave.length_kept C]; exact hj
  have hjA : j < A.s.tasks.length := by rw [hCt] at hjC; simpa using hjC
  have hCj : C.s.tasks.getD j default = SettleKeeps.joinedTask (A.s.tasks.getD j default) := by
    rw [hCt]; exact getD_map_task _ _ hjA
  rcases SettleLeave.pass_cases C hz j hjC with ⟨e, hr, hq⟩ | ⟨hst, hw⟩
  · rw [hget] at e
    have hAj : A.s.tasks.getD j default = t := by
      rcases joinedTask_cases (A.s.tasks.getD j default) with h | ⟨hsj, hwj, h⟩
      · rw [e, hCj, h]
      · exfalso
        rw [hCj, h] at e
        have hts : t.state = TaskRunning := by rw [e]; exact hsj
        have htw : t.wait = WaitJoin := by rw [e]; exact hwj
        rcases hs with hp | ⟨-, hwa⟩
        · rw [hts] at hp; exact absurd hp (by decide)
        · rw [htw] at hwa; exact absurd hwa (by decide)
    have hLow : Lower A.s (returnLacking C).s :=
      ⟨lowerLe_trans (by rw [hCt]; exact lowerLe_joined _) hL.tasks, hL.attests.trans hCa, hL.evidence.trans hCe⟩
    refine ⟨j, hjA, hAj, hLow, ?_⟩
    have hTC : t ∈ C.s.tasks := by rw [e]; exact SettleStill.getD_mem hjC
    rw [← e] at hr hq
    have hR := returnLacking_rows C hNC hTC hr hq
    unfold stepRow
    rw [rowAt_of hR, hCr]
  · exfalso
    rw [hget] at hst hw
    rcases hs with hp | ⟨-, hwa⟩
    · rw [hst] at hp; exact absurd hp (by decide)
    · rcases hw with h | h | h <;> rw [h] at hwa <;> exact absurd hwa (by decide)

/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_settleAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_settleAt
/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_gate
/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_rule
/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_no_finish' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_no_finish
/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_no_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_no_rejoin
/-- info: 'Workflow.NoObsoleteHold.SettleAll.fix_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fix_no_move
/-- info: 'Workflow.NoObsoleteHold.SettleAll.lowerLe_joined' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms lowerLe_joined
/--
info: 'Workflow.NoObsoleteHold.SettleAll.returnLacking_rows' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnLacking_rows
/-- info: 'Workflow.NoObsoleteHold.SettleAll.tail_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tail_back

end SettleAll

/-- After a `Settle`, every task the core holds, but one waiting for its agent, has a reason the spec names. -/
theorem settle_leaves_all : SettleLeavesAll := by
  intro x at_ _ hx hz t ht hh hnw
  rw [SettleLeave.settle_state] at hz ht hh ⊢
  have hfix : settlePass (settleAttestations { s := x, effects := [], «at» := at_ }) =
      settleAttestations { s := x, effects := [], «at» := at_ } := SettleFixpoint.settle_fixpoint _ hx.ids
  generalize settleAttestations { s := x, effects := [], «at» := at_ } = A at hz ht hh hfix ⊢
  have hleft := SettleLeave.pass_leaves _ hz t ht
  have hback := SettleAll.tail_back A hz t ht
  generalize (returnLacking (joinCarried (endOverRuns A none))).s = z at hz ht hh hleft hback ⊢
  have back : (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation) →
      ∃ j, j < A.s.tasks.length ∧ A.s.tasks.getD j default = t ∧ SettleAll.Lower A.s z ∧
        stepRow z t = stepRow A.s t ∧ (A.s.tasks.map (·.id)).Nodup ∧ A.s.attests = true := by
    intro hs
    obtain ⟨j, hj, hAj, hLow, hrow⟩ := hback hs
    refine ⟨j, hj, hAj, hLow, hrow, by rw [← hLow.tasks.ids]; exact hz.ids, ?_⟩
    rw [← hLow.attests]
    exact hz.attesting t ht hs
  have hok := SettleLeave.firstAttesting_ok t (hz.lines t ht).1 (hz.lines t ht).2.1
  obtain ⟨-, hnf, hrw⟩ := hh
  rcases hz.states t ht with hs | hs | hs | hs | hs
  · rcases hz.waits t ht hs with hw | hw | hw | hw
    · exact absurd hrw (by rw [hs, hw]; simp)
    · exact absurd ⟨hs, hw⟩ hnw
    · exact Or.inr (Or.inl ⟨hs, hw, hz.joins t ht hs hw⟩)
    · by_cases hj : JoinReady z t
      · by_cases hl : ReviewLets z t
        · by_cases hg : ¬ GateRead t ∨ GateOpen z t
          · exfalso
            obtain ⟨j, hjl, hAj, hLow, hrow, hN, ha⟩ := back (Or.inr ⟨hs, hw⟩)
            have hst := hz.stands t ht hs hw
            have hjA : JoinReady A.s t := SettleAll.joinReady_low hLow hj
            have hlA : ReviewLets A.s t := by
              unfold ReviewLets at hl ⊢
              rw [← hrow]
              exact hl
            have hwA : WorkStandsDoc A.s t := by
              have := hst.2
              unfold WorkStandsDoc at this ⊢
              rw [← hrow]
              exact this
            have hset : WaitsSettled A.s t := ⟨hs, hw, hjA, hst.1, hwA⟩
            by_cases hrj : implements t = false ∧ onMain t = false ∧
                (WorkRejected A.s t ∨ joinedCurrent A.s.tasks t = false)
            · exact SettleAll.fix_no_rejoin A hN ha hfix hjl hAj (Or.inr ⟨hrj.1, hrj.2.1, hset, hrj.2.2⟩) hok
            · refine SettleAll.fix_no_move A hN ha hfix hjl hAj ⟨hset, hrj, hlA⟩ ?_
              rcases hg with hg | hg
              · exact Or.inl hg
              · exact Or.inr (SettleAll.gateOpen_low hLow t hg)
          · obtain ⟨hg1, hg2⟩ := not_or.mp hg
            exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
              ⟨hs, hw, hj, hl, Classical.not_not.mp hg1, hg2, (hleft (Or.inr ⟨hs, hw⟩)).1⟩))))
        · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hw, hj, hl⟩)))
      · exact Or.inr (Or.inr (Or.inl ⟨hs, hw, hj⟩))
  · obtain ⟨j, hjl, hAj, hLow, -, hN, ha⟩ := back (Or.inl hs)
    by_cases hc : AttestationComplete z t
    · exact (SettleAll.fix_no_finish A hN ha hfix hjl hAj hs (SettleAll.complete_low hLow t hc)).elim
    · by_cases hi : RejoinsIdle z t
      · exact (SettleAll.fix_no_rejoin A hN ha hfix hjl hAj (Or.inl (SettleAll.rejoinsIdle_low hLow hi)) hok).elim
      · obtain ⟨h1, h2⟩ := hleft (Or.inl hs)
        refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hc, ?_⟩)))))
        rintro (h | h | h)
        · rw [h1] at h
          exact absurd h (by decide)
        · rw [h2] at h
          exact absurd h (by decide)
        · exact hi h
  · exact absurd (show Finished t from Or.inl (by unfold isDone; rw [hs]; decide)) hnf
  · exact absurd (show Finished t from Or.inl (by unfold isDone; rw [hs]; decide)) hnf
  · rcases hz.stopped t ht hs with hc | hc
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hc⟩))))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨hs, hc⟩))))))

/-- info: 'Workflow.NoObsoleteHold.settle_leaves_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_all

end Workflow.NoObsoleteHold
