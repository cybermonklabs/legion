import Engine.Proofs.R9A.AdmittedSlotFrame
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.Outbox.GrantSlotFrame
import Engine.Proofs.Ownership.GrantHandover
import Engine.Proofs.R9.HeldWorkingSlot

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- The same run key at both ends forces its active issue row throughout
this interval. The run epoch cannot leave and then recover that key. -/
theorem currentBetweenExactCuts (r : Runner Original) (first last : Nat) (key : EscalationKey)
    (before : (timed (r.state first)).current key) (after : (timed (r.state last)).current key) :
    ∀ k, first ≤ k → k ≤ last → (timed (r.state k)).current key := by
  have beforeInfo := before
  obtain ⟨initial, initialAt, initialKey, _⟩ := beforeInfo
  obtain ⟨later, laterAt, laterKey, _⟩ := after
  have epochAt (k : Nat) (lo : first ≤ k) (hi : k ≤ last) (row : Issue)
      (recorded : (world (r.state k)).dispatch.issues key.issue = some row) : row.row.basis.epoch = key.epoch := by
    obtain ⟨mid, midAt, leMid⟩ := R9A.issueRunEpochNeverDecreases r first key.issue initial initialAt k lo
    have sameMid := Option.some.inj (midAt.symm.trans recorded)
    subst mid
    obtain ⟨final, finalAt, leFinal⟩ := R9A.issueRunEpochNeverDecreases r k key.issue row recorded last hi
    have sameFinal := Option.some.inj (finalAt.symm.trans laterAt)
    subst final
    have i := congrArg EscalationKey.epoch initialKey
    have l := congrArg EscalationKey.epoch laterKey
    change key.epoch = initial.row.basis.epoch at i
    change key.epoch = later.row.basis.epoch at l
    omega
  have keep (offset : Nat) (upper : first + offset ≤ last) : (timed (r.state (first + offset))).current key := by
    induction offset with
    | zero => exact before
    | succ offset ih =>
      obtain ⟨old, oldAt, _, active⟩ := ih (by omega)
      obtain ⟨row, rowAt, _, _, retained⟩ := R9A.currentRowsAt r (first + offset) key.issue old oldAt
      have oldEpoch := epochAt (first + offset) (by omega) (by omega) old oldAt
      have newEpoch := epochAt (first + offset + 1) (by omega) upper row rowAt
      exact ⟨row, rowAt, congrArg (EscalationKey.mk key.issue) newEpoch.symm,
        retained active (newEpoch.trans oldEpoch.symm)⟩
  intro k lo hi
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lo
  exact keep offset hi

private theorem slotStepKeepsExact {s t : Fleet.State} (movement : Outbox.SlotChange s t)
    {key : EscalationKey} {res : Admission.Reservation} (held : res ∈ s.occupied) (belongs : res.key = key)
    (stillAdmitted : t.hasAdmittedSlot key) : res ∈ t.occupied := by
  cases movement
  case unchanged occupied _ _ => exact occupied.symm ▸ held
  case reserve added _ _ _ _ _ _ _ occupied _ _ => exact occupied.symm ▸ List.mem_cons_of_mem _ held
  case answer _ _ _ _ _ occupied _ _ _ => exact occupied.symm ▸ held
  case release released _ _ occupied _ _ =>
    rw [occupied]
    apply List.mem_filter.mpr
    refine ⟨held, ?_⟩
    by_cases same : res.key.issue = released.key.issue
    · obtain ⟨other, otherHeld, otherKey, _⟩ := stillAdmitted
      rw [occupied] at otherHeld
      have never := (List.mem_filter.mp otherHeld).2
      have exactIssue : other.key.issue = released.key.issue :=
        (congrArg EscalationKey.issue (otherKey.trans belongs.symm)).trans same
      simp [exactIssue] at never
    · simp [same]

/-- A run that remains current and admitted keeps the original held
reservation, not just another slot with the same issue number. -/
theorem admittedReservationThroughCurrentInterval (r : Runner Original) (boot : Boots r)
    (first last : Nat) (key : EscalationKey) (res : Admission.Reservation)
    (admitted : (fleet (r.state first)).hasAdmittedSlot key) (held : res ∈ (fleet (r.state first)).occupied)
    (belongs : res.key = key) (before : (timed (r.state first)).current key) (after : (timed (r.state last)).current key) :
    ∀ k, first ≤ k → k ≤ last → res ∈ (fleet (r.state k)).occupied := by
  have current := currentBetweenExactCuts r first last key before after
  have interval (offset : Nat) (upper : first + offset ≤ last) :
      (fleet (r.state (first + offset))).hasAdmittedSlot key ∧ res ∈ (fleet (r.state (first + offset))).occupied := by
    induction offset with
    | zero => exact ⟨admitted, held⟩
    | succ offset ih =>
      obtain ⟨wasAdmitted, wasHeld⟩ := ih (by omega)
      have next := R9A.currentAdmittedSlotPersists r boot (first + offset) key
        (current _ (by omega) (by omega)) wasAdmitted
      exact ⟨next, slotStepKeepsExact (Outbox.slotChangeAt r (first + offset)) wasHeld belongs next⟩
  intro k lo hi
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lo
  exact (interval offset hi).2

#print axioms currentBetweenExactCuts
#print axioms admittedReservationThroughCurrentInterval

theorem cutoverHasConclusionLabel (r : Runner Original) {m issue epoch : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (cutover : CutoverConclusion r m issue epoch owner target abort) :
    Ownership.Concludes (r.state m) (r.event m) issue (if abort then epoch + 1 else epoch) := by
  have label := cutover.2.1
  cases abort <;> rcases label with ran | ⟨attached, ran⟩
  · exact Or.inl ⟨epoch, target, ran, rfl⟩
  · exact Or.inr (Or.inr ⟨attached, Or.inl ⟨epoch, target, ran, rfl⟩⟩)
  · exact Or.inr (Or.inl ⟨epoch, ran, rfl⟩)
  · exact Or.inr (Or.inr ⟨attached, Or.inr ⟨epoch, ran, rfl⟩⟩)

/-- The actual installed issue row agrees with the new decider on the
same run and reservation, including on an abort. -/
theorem conclusionReflectsExactRun (r : Runner Original) {m epoch : Nat}
    {key : EscalationKey} {res : Admission.Reservation} {limits : Limits}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m key.issue epoch owner target abort)
    (run : CutoverRunAt (r.state (m + 1)) key (if abort then epoch + 1 else epoch) res) :
    ∃ row, (world (r.state (m + 1))).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧
      row.modeEpoch = (if abort then epoch + 1 else epoch) ∧
      NativeDrain.issueMode row = (if abort then owner else target) := by
  obtain ⟨installed, actual⟩ := Ownership.certifiedConclusionAt r m key.issue
    (if abort then epoch + 1 else epoch) configured (cutoverHasConclusionLabel r cutover)
  have sameOwner := OpaqueModeDrain.Phase.active.inj (actual.installed.1.symm.trans cutover.2.2.2.2.2.1)
  obtain ⟨row, found, epochMatches, mode⟩ := actual.reflection
  obtain ⟨⟨expected, exactRow, sameRun, _⟩, _⟩ := run
  have sameRow := Option.some.inj (exactRow.symm.trans found)
  subst expected
  exact ⟨row, found, sameRun, epochMatches, mode.trans sameOwner⟩

#print axioms cutoverHasConclusionLabel
#print axioms conclusionReflectsExactRun

/-- The exact reservation keeps its admitted route or committed grant
through a current run. It cannot be replaced by a different slot. -/
theorem admittedExactReservationPersists (r : Runner Original) (boot : Boots r) {first last : Nat}
    {key : EscalationKey} {res : Admission.Reservation} (later : first ≤ last)
    (current : ∀ k, first ≤ k → k < last → (timed (r.state k)).current key)
    (held : res ∈ (fleet (r.state first)).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state first)).grantReplies res.id = some (.committed grant)) :
    res ∈ (fleet (r.state last)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state last)).grantReplies res.id = some (.committed grant)) := by
  have atOffset (offset : Nat) (upper : first + offset ≤ last) :
      res ∈ (fleet (r.state (first + offset))).occupied ∧
      (res.route = .alreadyWorking ∨
        ∃ grant, (fleet (r.state (first + offset))).grantReplies res.id = some (.committed grant)) := by
    induction offset with
    | zero => exact ⟨held, admitted⟩
    | succ offset ih =>
      obtain ⟨previous, previousGrant⟩ := ih (by omega)
      exact R9.currentAdmittedReservationStays r boot (first + offset) key res
        (current _ (by omega) (by omega)) belongs previous previousGrant
  obtain ⟨offset, same⟩ := Nat.exists_eq_add_of_le later
  rw [same]
  exact atOffset offset (by omega)

#print axioms admittedExactReservationPersists

end Engine.V7.Contracts.Proofs.R9ADelivery
