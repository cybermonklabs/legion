import Engine.Proofs.R12_20.ReturnTail
import Engine.Proofs.R12b.PrefixSplice

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet FairContinuation R12b R12b.ParentTrace
open Engine.V7.Contracts.Proofs.R12a2

private def shared (merge : OpaqueMerge.State) := parentMatchedPrefix merge false
private theorem starts (merge : OpaqueMerge.State) :
    (returnSegment merge).state 0 = (shared merge).state 27 ∧
    (returnSegment merge).sender 0 = (shared merge).sender 27 :=
  ⟨(parentMatchedPrefixEnds merge false).1.symm, (parentMatchedPrefixEnds merge false).2.symm⟩

private def suffix (merge : OpaqueMerge.State) : Prefix Original 14 :=
  appendPrefix (returnSegment merge) (settleReturnSegment merge) rfl rfl

private theorem suffixEnd (merge : OpaqueMerge.State) :
    (suffix merge).state 14 = returnSettled merge ∧ (suffix merge).sender 14 = returnSettledMail :=
  appendPrefixEnd (returnSegment merge) (settleReturnSegment merge) rfl rfl

private def whole (merge : OpaqueMerge.State) : Prefix Original 41 :=
  appendPrefix (shared merge) (suffix merge) (starts merge).1 (starts merge).2

private theorem wholeEnds (merge : OpaqueMerge.State) :
    (returnedTail merge).state 0 = (whole merge).state 41 ∧
    (returnedTail merge).sender 0 = (whole merge).sender 41 :=
  let h := appendPrefixEnd (shared merge) (suffix merge) (starts merge).1 (starts merge).2
  ⟨((h.1).trans (suffixEnd merge).1).symm, ((h.2).trans (suffixEnd merge).2).symm⟩

def returnedRun (merge : OpaqueMerge.State) : Runner Original :=
  (whole merge).join (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2

private theorem earlyMoves (merge : OpaqueMerge.State) (n : Nat) (early : n < 27) :
    (returnedRun merge).state n = (parentRun merge false).state n ∧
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
  · change (if n < 27 then (shared merge).state n else (suffix merge).state (n-27)) = _
    rw [ite_eq_left early]; exact u.symm
  · change (if n < 27 then (shared merge).sender n else (suffix merge).sender (n-27)) = _
    rw [ite_eq_left early]; exact v.symm
  · change (if n < 27 then (shared merge).owner n else (suffix merge).owner (n-27)) = _
    rw [ite_eq_left early]; exact w.symm
  · change (if n < 27 then (shared merge).event n else (suffix merge).event (n-27)) = _
    rw [ite_eq_left early]; exact x.symm
  · change (if n < 27 then (shared merge).senderEvent n else (suffix merge).senderEvent (n-27)) = _
    rw [ite_eq_left early]; exact y.symm

private theorem segmentMoves (merge : OpaqueMerge.State) (k : Nat) (early : k < 14) :
    (returnedRun merge).owner (27+k) = (suffix merge).owner k ∧
    (returnedRun merge).event (27+k) = (suffix merge).event k ∧
    (returnedRun merge).senderEvent (27+k) = (suffix merge).senderEvent k := by
  have h := ((whole merge).joinBefore (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2).2 (27+k) (by omega)
  obtain ⟨a, b, c⟩ := h
  have after : ¬ 27+k < 27 := by omega
  have index : 27+k-27 = k := by omega
  change _ = (if 27+k < 27 then (shared merge).owner (27+k) else (suffix merge).owner (27+k-27)) at a
  change _ = (if 27+k < 27 then (shared merge).event (27+k) else (suffix merge).event (27+k-27)) at b
  change _ = (if 27+k < 27 then (shared merge).senderEvent (27+k) else (suffix merge).senderEvent (27+k-27)) at c
  rw [ite_eq_right after, index] at a b c
  exact ⟨a, b, c⟩

private theorem terminalMoves (merge : OpaqueMerge.State) (k : Nat) :
    (returnedRun merge).owner (41+k) = .daemon ∧ (returnedRun merge).event (41+k) = .fleet .tick ∧
      (returnedRun merge).senderEvent (41+k) = none := by
  exact ⟨(whole merge).joinOwnerAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k,
    (whole merge).joinEventAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k,
    (whole merge).joinSenderEventAtTail (returnedTail merge) rfl (wholeEnds merge).1 (wholeEnds merge).2 k⟩

private def entries (n : Nat) : Option Input :=
  if n < 27 then (parentInputTape false).at n else
    match n - 27 with
    | 0 => some (.agent (.base (.engine (.decide duty))))
    | 2 => some (.dispatch (.base (.engine (.engine (.create 2)))))
    | 3 | 5 => some (.dispatch (.base (.engine (.engine (.reparented 1)))))
    | 8 => some (.agent (.base (.engine (.decide freshReturnDuty))))
    | 12 => some (.senderAccepted freshReturnRef)
    | _ => none

def returnedInput : InputTrace := sampleScript entries (fun _ => true) {}

@[local simp] private theorem returnAt (n : Nat) : returnedInput.at n = entries n := by simp [returnedInput]

private theorem earlyInput {n : Nat} (early : n < 27) : returnedInput.at n = (parentInputTape false).at n := by
  simp [entries, early]

private theorem terminalInput (k : Nat) : returnedInput.at (41+k) = none := by
  simp [entries, show ¬ 41+k < 27 by omega, show 41+k-27 = k+14 by omega]

local macro "return_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] entries returnSegment settleReturnSegment nativeInputAt RuleRunner.Event.capturedFleet timedEvent DispatchCommand

@[local simp] private theorem suffixOwner (merge : OpaqueMerge.State) (n : Nat) :
    (suffix merge).owner n = if n < 6 then (returnSegment merge).owner n else (settleReturnSegment merge).owner (n-6) := rfl
@[local simp] private theorem suffixEvent (merge : OpaqueMerge.State) (n : Nat) :
    (suffix merge).event n = if n < 6 then (returnSegment merge).event n else (settleReturnSegment merge).event (n-6) := rfl
@[local simp] private theorem suffixSenderEvent (merge : OpaqueMerge.State) (n : Nat) :
    (suffix merge).senderEvent n = if n < 6 then (returnSegment merge).senderEvent n else (settleReturnSegment merge).senderEvent (n-6) := rfl

set_option maxHeartbeats 1500000 in
private theorem returnedRunFits (merge : OpaqueMerge.State) : CausalInputs (returnedRun merge) returnedInput := by
  let r := returnedRun merge
  have orig := parentRunCausalInputs merge false
  obtain ⟨⟨native, ready, stop, connected, answer, began, ended, wire, disconnect, agent,
    arrive, lose, silence, controller, dispatch, _, _, _, configuration⟩, readyCausal, stopCausal, senderCausal⟩ := orig
  have old (n : Nat) (h : n < 27) := earlyMoves merge n h
  have later (n : Nat) (h : 27 ≤ n) :
      (r.owner n = (suffix merge).owner (n-27) ∧ r.event n = (suffix merge).event (n-27) ∧
        r.senderEvent n = (suffix merge).senderEvent (n-27) ∧ n < 41) ∨
      (r.owner n = .daemon ∧ r.event n = .fleet .tick ∧ r.senderEvent n = none ∧ returnedInput.at n = none) := by
    by_cases earlier : n < 41
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
      simpa only [Nat.add_sub_cancel_left] using (Or.inl ⟨(segmentMoves merge k (by omega)).1,
        (segmentMoves merge k (by omega)).2.1, (segmentMoves merge k (by omega)).2.2, earlier⟩ :
          (_ ∧ _ ∧ _ ∧ _) ∨ _)
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 41 ≤ n by omega)
      exact Or.inr ⟨(terminalMoves merge k).1, (terminalMoves merge k).2.1, (terminalMoves merge k).2.2, terminalInput k⟩
  -- The only suffix input besides authoring and reparenting is the fresh reply.
  have lateInput (n : Nat) (h : 27 ≤ n) : ∀ item, returnedInput.at n = some item →
      (∃ e, item = .agent e) ∨ (∃ e, item = .dispatch e) ∨ (n = 39 ∧ item = .senderAccepted freshReturnRef) := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    intro item found
    return_cases k <;> simp [show ¬ 27 + _ < 27 by omega, Nat.add_sub_cancel_left] at found
    all_goals first | (subst item; exact Or.inl ⟨_, rfl⟩) |
      (subst item; exact Or.inr (Or.inl ⟨_, rfl⟩)) | (subst item; exact Or.inr (Or.inr ⟨rfl, rfl⟩))
  have nativeFit : NativeInputsFit r returnedInput := by
    constructor
    · intro n e picked
      by_cases early : n < 27
      · rw [earlyInput early]; exact native.1 n e (by rw [← (old n early).2.2.2.1]; exact picked)
      · rcases later n (by omega) with ⟨_, selected, _, within⟩ | ⟨_, selected, _, _⟩
        · rw [selected] at picked
          obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
          return_cases k <;> simp at picked
          all_goals omega
        · rw [selected] at picked; cases picked
    · intro n e specific arrived
      by_cases early : n < 27
      · rw [(old n early).2.2.2.1]; exact native.2 n e specific ((earlyInput early).symm.trans arrived)
      · rcases lateInput n (by omega) e arrived with ⟨_, rfl⟩ | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases specific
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
        rcases lateInput n (by omega) _ h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
      · intro e
        exact (early (witnessReady n id e)).elim
  · intro n receipt
    by_cases early : n < 27
    · rw [earlyInput early, (old n early).2.2.2.1]; exact stop n receipt
    · constructor
      · intro h
        rcases lateInput n (by omega) _ h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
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
        rcases lateInput n (by omega) _ h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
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
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, none, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp [show ¬ 27 + _ < 27 by omega] at action ⊢
        all_goals first | (subst req; rfl) | omega
      · cases none.symm.trans action
  · intro n req action
    by_cases early : n < 27
    · rw [earlyInput early]; exact lose n req ((old n early).2.2.2.2.symm.trans action)
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, none, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp at action
        all_goals omega
      · cases none.symm.trans action
  · intro n req action
    by_cases early : n < 27
    · rw [earlyInput early]; exact silence n req ((old n early).2.2.2.2.symm.trans action)
    · rcases later n (by omega) with ⟨_, _, label, within⟩ | ⟨_, _, none, _⟩
      · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
        rw [label] at action
        return_cases k <;> simp at action
        all_goals omega
      · cases none.symm.trans action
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
    · rcases lateInput n (by omega) _ event with ⟨_, h⟩ | ⟨_, h⟩ | ⟨atReply, identity⟩
      · cases h
      · cases h
      · obtain rfl : freshReturnRef = req := Input.senderAccepted.inj identity.symm
        exact ⟨38, by omega, by change RuleRunner.DurableReply ((returnedRun merge).state 38) freshReturnRef ≠ none
                                 intro impossible; cases impossible⟩

private theorem returnedRunTemporal (merge : OpaqueMerge.State) : Temporal (returnedRun merge) := by
  apply (whole merge).temporalJoin _ _ _ _ _ (returnedTailTemporal merge)
  intro n before episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail <;> first | cases active | omega

theorem originalReturnReplayFitsAndIsFair (merge : OpaqueMerge.State) :
    Boots (returnedRun merge) ∧ CausalInputs (returnedRun merge) returnedInput ∧ Temporal (returnedRun merge) := by
  refine ⟨?_, returnedRunFits merge, returnedRunTemporal merge⟩
  unfold Boots
  rw [(earlyMoves merge 0 (by decide)).1, (earlyMoves merge 0 (by decide)).2.1]
  exact (parentPairBoots merge).1

#print axioms originalReturnReplayFitsAndIsFair

end Engine.V7.Proofs.R12_20
