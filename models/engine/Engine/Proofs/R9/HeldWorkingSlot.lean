import Engine.Proofs.Outbox.GrantHeld

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A real release cannot remove this active admitted reservation: an
allocation is unique per issue, a committed reply cannot be a refusal,
and a current active row is not eligible for the release handler. -/
theorem currentAdmittedReservationStays (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (res : Admission.Reservation)
    (current : (timed (r.state n)).current key) (belongs : res.key = key)
    (held : res ∈ (fleet (r.state n)).occupied)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant)) :
    res ∈ (fleet (r.state (n + 1))).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (n + 1))).grantReplies res.id = some (.committed grant)) := by
  have frame := Outbox.slotChangeAt r n
  cases frame with
  | unchanged occupied _ replies =>
    rw [occupied, replies]
    exact ⟨held, admitted⟩
  | reserve newer _ _ _ _ _ _ _ occupied _ replies =>
    rw [occupied, replies]
    exact ⟨List.mem_cons_of_mem newer held, admitted⟩
  | answer id _ _ _ _ occupied _ fresh recorded =>
    rw [occupied]
    refine ⟨held, ?_⟩
    rcases admitted with old | ⟨grant, prior⟩
    · exact Or.inl old
    · refine Or.inr ⟨grant, ?_⟩
      by_cases same : res.id = id
      · rw [same, fresh] at prior
        cases prior
      · rw [recorded, put, ite_eq_right same]
        exact prior
  | release freeing freeingHeld allowed occupied _ replies =>
    have different : res.key.issue ≠ freeing.key.issue := by
      intro overlaps
      have exactRes := Outbox.occupiedReservationsAgree r boot n res freeing held freeingHeld overlaps
      subst freeing
      rcases allowed with ⟨reason, refused⟩ | ⟨releasedRow, found, denied⟩
      · rcases admitted with old | ⟨grant, prior⟩
        · rw [Outbox.alreadyWorkingSlotHasNoGrantReply r boot n res held old] at refused
          cases refused
        · rw [prior] at refused
          cases refused
      · obtain ⟨row, currentRow, sameKey, active⟩ := current
        rw [belongs] at found denied
        have sameRow := Option.some.inj (found.symm.trans currentRow)
        subst releasedRow
        rcases denied with wrong | done | stopped | frozen | triaged
        · exact wrong sameKey.symm
        · unfold Issue.active at active
          rw [done] at active
          rcases active with impossible | impossible | impossible | impossible <;> cases impossible
        · unfold Issue.active at active
          rw [stopped] at active
          rcases active with impossible | impossible | impossible | impossible <;> cases impossible
        · unfold Issue.active at active
          rw [frozen] at active
          rcases active with impossible | impossible | impossible | impossible <;> cases impossible
        · unfold Issue.active at active
          rw [triaged] at active
          rcases active with impossible | impossible | impossible | impossible <;> cases impossible
    rw [occupied, replies]
    exact ⟨List.mem_filter.mpr ⟨held, by simp [different]⟩, admitted⟩

theorem currentAdmittedSlotStays (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (active : (timed (r.state n)).current key) (held : (fleet (r.state n)).hasAdmittedSlot key) :
    (fleet (r.state (n + 1))).hasAdmittedSlot key := by
  obtain ⟨res, inSlots, belongs, admitted⟩ := held
  have ⟨inNext, stillAdmitted⟩ := currentAdmittedReservationStays r boot n key res active belongs inSlots admitted
  exact ⟨res, inNext, belongs, stillAdmitted⟩

#print axioms currentAdmittedReservationStays
#print axioms currentAdmittedSlotStays

end Engine.V7.Contracts.Proofs.R9
