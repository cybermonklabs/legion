import Engine.Proofs.R9ADelivery.DrainOrigin

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem lastActiveCut (p : Nat → Prop) (initial : p 0) (n : Nat) (nonzero : 0 < n) :
    ∃ m < n, p m ∧ ∀ j, m < j → j < n → ¬ p j := by
  classical
  induction n with
  | zero => exact (Nat.lt_irrefl _ nonzero).elim
  | succ n ih =>
    by_cases atLast : p n
    · exact ⟨n, Nat.lt_succ_self _, atLast, fun j lower upper => (by omega : False).elim⟩
    · have nPositive : 0 < n := by
        by_cases same : n = 0
        · exact (atLast (same.symm ▸ initial)).elim
        · omega
      obtain ⟨m, earlier, active, last⟩ := ih nPositive
      refine ⟨m, by omega, active, ?_⟩
      intro j lower upper found
      by_cases same : j = n
      · exact atLast (same ▸ found)
      · exact last j lower (by omega) found

/-- Every draining cut of a configured booted issue has a real preceding
owner-to-target fence. Its exact generation persists continuously since
that fence; this does not assume that the drain remains forever. -/
theorem initialDrainingCutHasExactFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) (old target : Mode)
    (draining : IssueDrainPhase (r.state n) issue old target) :
    ∃ fence epoch, fence < n ∧ IssueFenceAt r issue epoch fence old target ∧
      ∀ j, fence < j → j ≤ n → IssueDrainPhase (r.state j) issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch = epoch + 1 := by
  let active := fun j => ∃ owner, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active owner
  have atBoot : active 0 := by
    obtain ⟨_, _, _, fleetEq⟩ := boot.1
    refine ⟨.a2, ?_⟩
    change ((r.state 0).native.drain.ledger (r.state 0).fleet issue).phase = .active .a2
    rw [boot.2.2.2.2.2, fleetEq]
    rfl
  have proper : 0 < n := by
    by_cases same : n = 0
    · subst n
      obtain ⟨_, a⟩ := atBoot
      cases a.symm.trans draining
    · omega
  obtain ⟨fence, earlier, ⟨owner, before⟩, last⟩ := lastActiveCut active atBoot n proper
  have inactive (j : Nat) (lo : fence < j) (hi : j ≤ n) : ¬ active j := by
    intro actual
    by_cases final : j = n
    · subst j
      obtain ⟨_, phase⟩ := actual
      cases phase.symm.trans draining
    · exact last j lo (by omega) actual
  obtain ⟨priorOld, priorTarget, afterFence⟩ : ∃ o t, IssueDrainPhase (r.state (fence + 1)) issue o t := by
    cases phase : ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).phase with
    | active mode => exact (inactive (fence + 1) (by omega) (by omega) ⟨mode, phase⟩).elim
    | draining o t => exact ⟨o, t, phase⟩
  obtain ⟨exactFence, afterEpoch⟩ := activeEntersDrainAt r configured fence issue owner priorOld priorTarget before afterFence
  have bounded (offset : Nat) (hi : fence + 1 + offset ≤ n) :
      IssueDrainPhase (r.state (fence + 1 + offset)) issue priorOld priorTarget ∧
        ((r.state (fence + 1 + offset)).native.drain.ledger (timed (r.state (fence + 1 + offset))) issue).epoch =
          ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch + 1 := by
    induction offset with
    | zero => exact ⟨afterFence, afterEpoch⟩
    | succ offset ih =>
      have prior := ih (by omega)
      have next := nonactiveEdgeKeepsDraining r configured (fence + 1 + offset) issue prior.1
        (fun owner h => inactive _ (by omega) hi ⟨owner, h⟩)
      exact ⟨next.1, next.2.trans prior.2⟩
  have samePhase (j : Nat) (lo : fence < j) (hi : j ≤ n) :
      IssueDrainPhase (r.state j) issue priorOld priorTarget ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch =
          ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch + 1 := by
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (Nat.succ_le_of_lt lo)
    exact bounded offset hi
  have owners := OpaqueModeDrain.Phase.draining.inj ((samePhase n earlier (Nat.le_refl _)).1.symm.trans draining)
  obtain ⟨rfl, rfl⟩ := owners
  exact ⟨fence, _, earlier, exactFence, samePhase⟩

#print axioms initialDrainingCutHasExactFence

end Engine.V7.Contracts.Proofs.R9ADelivery
