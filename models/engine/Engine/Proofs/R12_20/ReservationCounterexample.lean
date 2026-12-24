import Engine.Proofs.R12_20.ReservationTail
import Engine.Proofs.R12b.PrefixSplice

namespace Engine.V7.Proofs.R12_20.ReservationReopening

open Engine.V6 Contracts TimedFleet FairContinuation R12b R12b.ParentTrace
open Engine.V7.Contracts.Proofs.R12a2

private def shared := capacityTwoPrefix
private def whole (merge : OpaqueMerge.State) : Prefix Original 37 :=
  appendPrefix (shared merge) (reservationSegment merge)
    (congrArg widen (parentMatchedPrefixEnds merge false).1).symm (parentMatchedPrefixEnds merge false).2.symm

private theorem wholeEnds (merge : OpaqueMerge.State) :
    (returnedTail merge).state 0 = (whole merge).state 37 ∧
    (returnedTail merge).sender 0 = (whole merge).sender 37 := by
  exact ⟨rfl, rfl⟩

def returnedRun (merge : OpaqueMerge.State) : Runner Original :=
  (whole merge).join (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2

private theorem earlyMoves (merge : OpaqueMerge.State) (n : Nat) (early : n < 27) :
    (returnedRun merge).state n = widen ((parentRun merge false).state n) ∧
    (returnedRun merge).sender n = (parentRun merge false).sender n ∧
    (returnedRun merge).owner n = (parentRun merge false).owner n ∧
    (returnedRun merge).event n = (parentRun merge false).event n ∧
    (returnedRun merge).senderEvent n = (parentRun merge false).senderEvent n := by
  have ahead := (whole merge).joinBefore (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2
  obtain ⟨a, b⟩ := ahead.1 n (by omega)
  obtain ⟨c, d, e⟩ := ahead.2 n (by omega)
  obtain ⟨u, v⟩ := (parentRunBefore merge false).1 n (by omega)
  obtain ⟨w, x, y⟩ := (parentRunBefore merge false).2 n early
  refine ⟨a.trans (?_ : (whole merge).state n = _), b.trans ?_, c.trans ?_, d.trans ?_, e.trans ?_⟩
  · change (if n < 27 then (shared merge).state n else (reservationSegment merge).state (n-27)) = _
    rw [ite_eq_left early]; exact congrArg widen u.symm
  · change (if n < 27 then (shared merge).sender n else (reservationSegment merge).sender (n-27)) = _
    rw [ite_eq_left early]; exact v.symm
  · change (if n < 27 then (shared merge).owner n else (reservationSegment merge).owner (n-27)) = _
    rw [ite_eq_left early]; exact w.symm
  · change (if n < 27 then (shared merge).event n else (reservationSegment merge).event (n-27)) = _
    rw [ite_eq_left early]; exact x.symm
  · change (if n < 27 then (shared merge).senderEvent n else (reservationSegment merge).senderEvent (n-27)) = _
    rw [ite_eq_left early]; exact y.symm

private theorem segmentMoves (merge : OpaqueMerge.State) (k : Nat) (early : k < 10) :
    (returnedRun merge).owner (27+k) = (reservationSegment merge).owner k ∧
    (returnedRun merge).event (27+k) = (reservationSegment merge).event k ∧
    (returnedRun merge).senderEvent (27+k) = (reservationSegment merge).senderEvent k := by
  have h := ((whole merge).joinBefore (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2).2 (27+k) (by omega)
  obtain ⟨a, b, c⟩ := h
  have after : ¬ 27+k < 27 := by omega
  have index : 27+k-27 = k := by omega
  change _ = (if 27+k < 27 then (shared merge).owner (27+k) else (reservationSegment merge).owner (27+k-27)) at a
  change _ = (if 27+k < 27 then (shared merge).event (27+k) else (reservationSegment merge).event (27+k-27)) at b
  change _ = (if 27+k < 27 then (shared merge).senderEvent (27+k) else (reservationSegment merge).senderEvent (27+k-27)) at c
  rw [ite_eq_right after, index] at a b c
  exact ⟨a, b, c⟩

private theorem terminalMoves (merge : OpaqueMerge.State) (k : Nat) :
    (returnedRun merge).owner (37+k) = .daemon ∧ (returnedRun merge).event (37+k) = .fleet .tick ∧
      (returnedRun merge).senderEvent (37+k) = none := by
  exact ⟨(whole merge).joinOwnerAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k,
    (whole merge).joinEventAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k,
    (whole merge).joinSenderEventAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k⟩

private def entries (n : Nat) : Option Input :=
  if n < 27 then (parentInputTape false).at n else
    match n - 27 with
    | 0 => some (.agent (.base (.engine (.decide duty))))
    | 4 => some (.eligibility blockChild)
    | 8 => some (.senderAccepted refusedRequest)
    | _ => none

def returnedInput : InputTrace := sampleScript entries (fun _ => true) {}

@[local simp] private theorem returnAt (n : Nat) : returnedInput.at n = entries n := by simp [returnedInput]

private theorem earlyInput {n : Nat} (early : n < 27) : returnedInput.at n = (parentInputTape false).at n := by
  simp [entries, early]

private theorem terminalInput (k : Nat) : returnedInput.at (37+k) = none := by
  simp [entries, show ¬ 37+k < 27 by omega, show 37+k-27 = k+10 by omega]

local macro "return_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] entries reservationSegment nativeInputAt RuleRunner.Event.capturedFleet timedEvent DispatchCommand

set_option maxHeartbeats 1500000 in
private theorem returnedRunFits (merge : OpaqueMerge.State) : CausalInputs (returnedRun merge) returnedInput := by
  let r := returnedRun merge
  have orig := parentRunCausalInputs merge false
  obtain ⟨⟨native, ready, stop, connected, answer, began, ended, wire, disconnect, agent,
    arrive, lose, silence, controller, dispatch, _, _, _, configuration⟩, readyCausal, stopCausal, senderCausal⟩ := orig
  have old (n : Nat) (h : n < 27) := earlyMoves merge n h
  have later (n : Nat) (h : 27 ≤ n) :
      (r.owner n = (reservationSegment merge).owner (n-27) ∧ r.event n = (reservationSegment merge).event (n-27) ∧
        r.senderEvent n = (reservationSegment merge).senderEvent (n-27) ∧ n < 37) ∨
      (r.owner n = .daemon ∧ r.event n = .fleet .tick ∧ r.senderEvent n = none ∧ returnedInput.at n = none) := by
    by_cases earlier : n < 37
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
      simpa only [Nat.add_sub_cancel_left] using (Or.inl ⟨(segmentMoves merge k (by omega)).1,
        (segmentMoves merge k (by omega)).2.1, (segmentMoves merge k (by omega)).2.2, earlier⟩ :
          (_ ∧ _ ∧ _ ∧ _) ∨ _)
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 37 ≤ n by omega)
      exact Or.inr ⟨(terminalMoves merge k).1, (terminalMoves merge k).2.1, (terminalMoves merge k).2.2, terminalInput k⟩
  have lateInput (n : Nat) (h : 27 ≤ n) : ∀ item, returnedInput.at n = some item →
      item = .agent (.base (.engine (.decide duty))) ∨
      (n = 31 ∧ item = .eligibility blockChild) ∨ (n = 35 ∧ item = .senderAccepted refusedRequest) := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    intro item found
    return_cases k <;> simp [show ¬ 27 + _ < 27 by omega, Nat.add_sub_cancel_left] at found
    all_goals first | (subst item; exact Or.inl rfl) |
      (subst item; exact Or.inr (Or.inl ⟨rfl, rfl⟩)) | (subst item; exact Or.inr (Or.inr ⟨rfl, rfl⟩))
  have nativeFit : NativeInputsFit r returnedInput := by
    constructor
    · intro n e picked
      by_cases early : n < 27
      · rw [earlyInput early]; exact native.1 n e (by rw [← (old n early).2.2.2.1]; exact picked)
      · rcases later n (by omega) with ⟨_, selected, _, within⟩ | ⟨_, selected, _, _⟩
        · rw [selected] at picked
          obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
          return_cases k <;> simp [show ¬ 27 + _ < 27 by omega] at picked ⊢
          all_goals first | (subst e; rfl) | omega
        · rw [selected] at picked; cases picked
    · intro n e specific arrived
      by_cases early : n < 27
      · rw [(old n early).2.2.2.1]; exact native.2 n e specific ((earlyInput early).symm.trans arrived)
      · rcases lateInput n (by omega) e arrived with rfl | ⟨rfl, rfl⟩ | ⟨_, rfl⟩
        · cases specific
        · rw [(segmentMoves merge 4 (by decide)).2.1]
          rfl
        · cases specific
  have witnessReady (n id : Nat) (event : r.event n = .ingress (.ready id)) : n < 27 := by
    apply Nat.lt_of_not_ge
    intro lower
    rcases later n lower with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
    · rw [label] at event
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lower
      return_cases k <;> simp at event
      all_goals omega
    · rw [label] at event; cases event
  have witnessStop (n : Nat) (stop : StopReceipt) (event : r.event n = .ingress (.stopFeed stop)) : n < 27 := by
    apply Nat.lt_of_not_ge
    intro lower
    rcases later n lower with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
    · rw [label] at event
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lower
      return_cases k <;> simp at event
      all_goals omega
    · rw [label] at event; cases event
  refine ⟨⟨nativeFit, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id
    by_cases early : n < 27
    · rw [earlyInput early, (old n early).2.2.2.1]; exact ready n id
    · constructor
      · intro h
        rcases lateInput n (by omega) _ h with h | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
      · intro e
        exact (early (witnessReady n id e)).elim
  · intro n receipt
    by_cases early : n < 27
    · rw [earlyInput early, (old n early).2.2.2.1]; exact stop n receipt
    · constructor
      · intro h
        rcases lateInput n (by omega) _ h with h | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
      · intro e
        exact (early (witnessStop n receipt e)).elim
  · intro n id picked
    by_cases early : n < 27
    · have oldLabel : Seen (parentRun merge false) n (.connected id) := by simpa only [Seen, ← (old n early).2.2.2.1] using picked
      obtain ⟨k, lower, h⟩ := connected n id oldLabel
      exact ⟨k, lower, (earlyInput (by omega)).trans h⟩
    · rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [Seen, label] at picked
        return_cases k <;> simp at picked
        all_goals omega
      · rw [Seen, label] at picked; cases picked
  · intro n ask picked
    by_cases early : n < 27
    · have oldLabel : Seen (parentRun merge false) n (.base (.engine (.engine (.answerAsk ask)))) :=
        by simpa only [Seen, ← (old n early).2.2.2.1] using picked
      obtain ⟨a, found, h⟩ := answer n ask oldLabel
      exact ⟨a, by rw [(old n early).1]; exact found, (earlyInput early).trans h⟩
    · rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [Seen, label] at picked
        return_cases k <;> simp at picked
        all_goals omega
      · rw [Seen, label] at picked; cases picked
  · intro n ep picked
    by_cases early : n < 27
    · have label := (old n early).2.2.2.1.trans (((parentRunBefore merge false).2 n early).2.1)
      rw [Seen, label] at picked
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail <;>
        first | cases picked | omega
    · rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [Seen, label] at picked
        return_cases k <;> simp at picked
        all_goals omega
      · rw [Seen, label] at picked; cases picked
  · intro n ep
    by_cases early : n < 27
    · rw [earlyInput early, (old n early).2.2.2.1]; exact ended n ep
    · refine ⟨?_, ?_⟩
      · intro h
        rcases lateInput n (by omega) _ h with h | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
      · intro picked
        rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
        · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
          rw [label] at picked
          return_cases k <;> simp at picked
          all_goals omega
        · rw [label] at picked; cases picked
  · intro n id picked
    by_cases early : n < 27
    · rw [earlyInput early]; exact wire n id (by rw [← (old n early).2.2.2.1]; exact picked)
    · rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at picked; return_cases k <;> simp at picked
        all_goals omega
      · rw [label] at picked; cases picked
  · intro n picked
    by_cases early : n < 27
    · rw [earlyInput early]; exact disconnect n (by rw [← (old n early).2.2.2.1]; exact picked)
    · rcases later n (by omega) with ⟨_, label, _, within⟩ | ⟨_, label, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at picked; return_cases k <;> simp at picked
        all_goals omega
      · rw [label] at picked; cases picked
  · intro n e mail owns picked
    by_cases early : n < 27
    · obtain ⟨_, _, o, l, s⟩ := old n early
      rw [earlyInput early]; exact agent n e (s.symm.trans mail) (o.symm.trans owns) (by rw [← l]; exact picked)
    · rcases later n (by omega) with ⟨o, l, _, within⟩ | ⟨o, _, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [o] at owns; rw [l] at picked
        return_cases k <;> simp [show ¬ 27 + _ < 27 by omega] at owns picked ⊢
        all_goals first | (subst e; rfl) | contradiction | omega
      · cases o.symm.trans owns
  · intro n req action
    by_cases early : n < 27
    · rw [earlyInput early]; exact arrive n req ((old n early).2.2.2.2.symm.trans action)
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, empty, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp [show ¬ 27 + _ < 27 by omega] at action ⊢
        all_goals first | (subst req; rfl) | omega
      · cases empty.symm.trans action
  · intro n req action
    by_cases early : n < 27
    · rw [earlyInput early]; exact lose n req ((old n early).2.2.2.2.symm.trans action)
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, empty, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp at action
        all_goals omega
      · cases empty.symm.trans action
  · intro n req action
    by_cases early : n < 27
    · rw [earlyInput early]; exact silence n req ((old n early).2.2.2.2.symm.trans action)
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, empty, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp at action
        all_goals omega
      · cases empty.symm.trans action
  · intro n e owns event
    by_cases early : n < 27
    · rw [earlyInput early]; exact controller n e ((old n early).2.2.1.symm.trans owns)
        (by rw [← (old n early).2.2.2.1]; exact event)
    · rcases later n (by omega) with ⟨o, _, _, within⟩ | ⟨o, _, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [o] at owns
        return_cases k <;> simp at owns
        all_goals omega
      · cases o.symm.trans owns
  · intro n e owns event command
    by_cases early : n < 27
    · rw [earlyInput early]; exact dispatch n e ((old n early).2.2.1.symm.trans owns)
        (by rw [Seen, ← (old n early).2.2.2.1]; exact event) command
    · rcases later n (by omega) with ⟨o, l, _, within⟩ | ⟨o, _, _, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [o] at owns; rw [Seen, l] at event
        return_cases k <;> simp [show ¬ 27 + _ < 27 by omega] at owns event ⊢
        all_goals first | (subst e; exact command.elim) | (subst e; rfl) | omega
      · cases o.symm.trans owns
  · rw [(old 0 (by decide)).1]; exact configuration
  · intro n id event
    have early := witnessReady n id event
    obtain ⟨m, past, key, written⟩ := readyCausal n id (by rw [← (old n early).2.2.2.1]; exact event)
    refine ⟨m, past, key, ?_, ?_, ?_⟩
    · simpa only [Seen, (old m (by omega)).2.2.2.1] using written.1
    · rw [(old (m+1) (by omega)).1]; exact written.2.1
    · have interior : m+1 < 27 := by omega
      rw [(old (m+1) interior).1]; exact written.2.2
  · intro n receipt event
    have early := witnessStop n receipt event
    have selected := (parentRunBefore merge false).2 n early
    rw [(old n early).2.2.2.1, selected.2.1] at event
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail <;>
      first | cases event | omega
  · intro n req event
    by_cases early : n < 27
    · obtain ⟨m, before, written⟩ := senderCausal n req ((earlyInput early).symm.trans event)
      exact ⟨m, before, by rw [(old m (by omega)).1]; exact written⟩
    · rcases lateInput n (by omega) _ event with h | ⟨_, h⟩ | ⟨received, same⟩
      · cases h
      · cases h
      · obtain rfl : refusedRequest = req := Input.senderAccepted.inj same.symm
        refine ⟨34, by omega, ?_⟩
        change RuleRunner.DurableReply ((returnedRun merge).state 34) refusedRequest ≠ none
        intro missing
        cases missing

private theorem returnedRunTemporal (merge : OpaqueMerge.State) : Temporal (returnedRun merge) := by
  apply (whole merge).temporalJoin _ _ _ _ _ (returnedTailTemporal merge)
  intro n before episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail <;> first | cases active | omega

theorem originalProvisionalCancellationCounterexample (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r returnedInput ∧ Temporal r ∧ ¬ ParentReconcile r (project r returnedInput) := by
  let r := returnedRun merge
  have boot : Boots r := by
    unfold Boots
    rw [(earlyMoves merge 0 (by decide)).1, (earlyMoves merge 0 (by decide)).2.1]
    exact ⟨⟨2, 1, 1, rfl⟩, ⟨.a2, rfl⟩, (by intro _ bad; cases bad), (by intro _ bad; cases bad), rfl, rfl⟩
  refine ⟨r, boot, returnedRunFits merge, returnedRunTemporal merge, ?_⟩
  have states (m : Nat) (later : 37 ≤ m) :
      (fleet (r.state m)).engine.decisions duty = some .takeWork ∧
      (fleet (r.state m)).engine.parentEffects duty = none ∧
      (fleet (r.state m)).engine.cancelledChoices duty = some .childAdmitted ∧
      duty.current (world (r.state m)) ∧ ¬ ParentCancellation.childAdmitted.matches duty (world (r.state m)) := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    have same : r.state (37+k) = (returnedTail merge).state k :=
      (whole merge).joinStateAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k
    rw [same]
    obtain ⟨_, _, decided, _, cancelled, effect, current, priorReason⟩ := provisionalCancellationReturnsSameDecision merge
    exact ⟨decided, effect, cancelled, current, priorReason⟩
  intro clause
  obtain ⟨m, later, effect | ⟨why, cancelled, reason⟩⟩ := clause.2.2 37 duty .takeWork
    (states 37 (Nat.le_refl _)).1 (states 37 (Nat.le_refl _)).2.2.2.1
  · rw [(states (m+1) (by omega)).2.1] at effect; cases effect
  · rw [(states (m+1) (by omega)).2.2.1] at cancelled
    obtain rfl : ParentCancellation.childAdmitted = why := Option.some.inj cancelled
    exact (states m later).2.2.2.2 reason

#print axioms originalProvisionalCancellationCounterexample

end Engine.V7.Proofs.R12_20.ReservationReopening
