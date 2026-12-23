import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6

private theorem otherDuty {i epoch : Nat} {a b : NativeDuties.Duty} (different : a ≠ b) :
    ((i, epoch, a) : NativeDutyDrain.Address) ≠ (i, epoch, b) := by
  intro same
  exact different (congrArg (fun p : NativeDutyDrain.Address => p.2.2) same)

private theorem otherEpoch {i old future : Nat} {before after : NativeDuties.Duty} (later : old < future) :
    ((i, old, before) : NativeDutyDrain.Address) ≠ (i, future, after) := by
  intro same
  exact (Nat.ne_of_lt later) (congrArg (fun p : NativeDutyDrain.Address => p.2.1) same)

/-- A fresh drain epoch with only one open answer debt needs precisely one
carry. The old snapshot fixes which debt has to be covered; the current
fleet, not the proposal, determines whether that debt is still open. -/
theorem answerCarryCoversFrozenCut (d : NativeDutyDrain.State) (before after : TimedFleet.State)
    (i epoch answerOwed : Nat) (debt : NativeDutyDrain.Debt)
    (fresh : ∀ duty, d.snapshots (i, epoch, duty) = none ∧ d.proposals (i, epoch, duty) = none ∧
      d.dispositions (i, epoch, duty) = none)
    (frozen : d.growingCuts (i, epoch) = none)
    (onlyAnswer : ∀ duty, NativeDutyDrain.eligible before i duty =
      if duty = .work answerOwed then some debt else none)
    (openNow : NativeDutyDrain.eligible after i (.work answerOwed) = some debt)
    (undecided : (NativeDuties.world after).dispatch.decided answerOwed = none)
    (notInvalidated : ¬ ∃ row, (NativeDuties.world after).dispatch.issues debt.key.issue = some row ∧
      (debt.key ≠ row.key debt.key.issue ∨ row.closed = some debt.key ∨
        ∃ stop, row.stopped = some stop ∧ stop.stopped = debt.key)) :
    let fence := d.fence before i .a2 epoch
    let carried := fence.record i epoch (.work answerOwed) ⟨debt, .carry⟩
    NativeDutyDrain.CanRecord fence after i .a2 epoch (.work answerOwed) ⟨debt, .carry⟩ ∧
      carried.covered after i .a2 epoch ∧
      carried.resolve after i epoch (.work answerOwed) = some ⟨debt, .carry⟩ := by
  dsimp only
  let fence := d.fence before i .a2 epoch
  let carried := fence.record i epoch (.work answerOwed) ⟨debt, .carry⟩
  have cut (duty : NativeDuties.Duty) : carried.cut after i .a2 epoch duty =
      if duty = .work answerOwed then some debt else none := by
    rw [NativeDutyDrain.State.frozenCut (show carried.growingCuts (i, epoch) = none from frozen)]
    by_cases same : duty = .work answerOwed <;>
      simp [carried, NativeDutyDrain.State.record, fence, NativeDutyDrain.State.fence,
        onlyAnswer, (fresh duty).1, same]
  have saved : carried.proposals (i, epoch, .work answerOwed) = some ⟨debt, .carry⟩ := by
    simp [carried, NativeDutyDrain.State.record, put]
  have resolved : carried.resolve after i epoch (.work answerOwed) = some ⟨debt, .carry⟩ := by
    refine NativeDutyDrain.State.resolveCarry (fresh (.work answerOwed)).2.2 saved ?_ ?_ openNow
    · intro handled
      exact handled undecided
    · rintro (invalid | impossible)
      · exact notInvalidated invalid
      · cases impossible
  refine ⟨.carry debt debt (by
    change carried.cut after i .a2 epoch (.work answerOwed) = some debt
    rw [cut, ite_eq_left rfl]) openNow
    ⟨rfl, rfl, rfl, fun _ same => same⟩, ⟨?_, ?_⟩, resolved⟩
  · intro duty stored found
    by_cases same : duty = .work answerOwed
    · subst duty
      rw [resolved]
      rfl
    · rw [cut, ite_eq_right same] at found
      cases found
  · intro duty record found
    by_cases same : duty = .work answerOwed
    · subst duty
      rw [resolved]
      rfl
    · change put d.proposals (i, epoch, NativeDuties.Duty.work answerOwed) (some _) (i, epoch, duty) = _ at found
      rw [show put d.proposals (i, epoch, NativeDuties.Duty.work answerOwed) (some ⟨debt, .carry⟩)
        (i, epoch, duty) = none by simp [put, otherDuty (i := i) (epoch := epoch) same, (fresh duty).2.1]] at found
      cases found

/-- Concluding one abort cannot pre-empt the fresh typed address for a later
fence. The exact installed epoch may advance, but none of these writes is
indexed by that later epoch. -/
theorem answerCarryKeepsFutureCutFresh (d : NativeDutyDrain.State) (before after : TimedFleet.State)
    (i old future id : Nat) (debt : NativeDutyDrain.Debt) (later : old < future)
    (fresh : ∀ duty, d.snapshots (i, future, duty) = none ∧ d.proposals (i, future, duty) = none ∧
      d.dispositions (i, future, duty) = none) :
    let fence := d.fence before i .a2 old
    let carried := fence.record i old (.work id) ⟨debt, .carry⟩
    let aborted := carried.conclude after i .a2 old .a2 (old + 2)
    ∀ duty, aborted.snapshots (i, future, duty) = none ∧ aborted.proposals (i, future, duty) = none ∧
      aborted.dispositions (i, future, duty) = none := by
  dsimp only
  intro duty
  simp [NativeDutyDrain.State.fence, NativeDutyDrain.State.record, NativeDutyDrain.State.conclude,
    put, Nat.ne_of_gt later, (otherEpoch (i := i) (before := .work id) (after := duty) later).symm, fresh duty]

#print axioms answerCarryCoversFrozenCut
#print axioms answerCarryKeepsFutureCutFresh

end Engine.V7.Contracts.Proofs.R9
