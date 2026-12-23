import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9A.NativeLeaseFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def ModeChangedAt (r : Runner Original) (n k : Nat) (issue : IssueId) (epoch : Nat) : Prop :=
  n ≤ k ∧
  (∀ j, n ≤ j → j ≤ k → ∀ row, (world (r.state j)).dispatch.issues issue = some row → row.modeEpoch = epoch) ∧
  ∃ row, (world (r.state (k + 1))).dispatch.issues issue = some row ∧ row.modeEpoch ≠ epoch

private theorem firstModeChange (r : Runner Original) (n m : Nat) (issue : IssueId) (start final : Issue)
    (later : n ≤ m) (found : (world (r.state n)).dispatch.issues issue = some start)
    (changed : (world (r.state m)).dispatch.issues issue = some final) (different : final.modeEpoch ≠ start.modeEpoch) :
    ∃ k < m, ModeChangedAt r n k issue start.modeEpoch := by
  let stable (upper : Nat) := ∀ j, n ≤ j → j ≤ upper → ∀ row,
    (world (r.state j)).dispatch.issues issue = some row → row.modeEpoch = start.modeEpoch
  have splitAt (d : Nat) : stable (n + d) ∨ ∃ k < n + d, ModeChangedAt r n k issue start.modeEpoch := by
    induction d with
    | zero =>
      refine Or.inl fun j lo hi row stored => ?_
      have now : j = n := by omega
      subst j
      cases Option.some.inj (found.symm.trans stored)
      rfl
    | succ d previous =>
      rcases previous with steady | ⟨k, early, witness⟩
      · obtain ⟨row, known, _⟩ := Outbox.issueRunEpochAdvances r n issue start found (n + d + 1) (by omega)
        by_cases same : row.modeEpoch = start.modeEpoch
        · refine Or.inl fun j lo hi issueAt stored => ?_
          by_cases early : j ≤ n + d
          · exact steady j lo early issueAt stored
          · have last : j = n + d + 1 := by omega
            subst j
            cases Option.some.inj (known.symm.trans stored)
            exact same
        · exact Or.inr ⟨n + d, by omega, Nat.le_add_right .., steady, row, known, same⟩
      · exact Or.inr ⟨k, by omega, witness⟩
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  exact (splitAt d).resolve_left (fun steady => different (steady _ later (Nat.le_refl _) final changed))

/-- If the mode epoch changes while the same admitted run stays current,
locate the first exact move. Before that move the native owner still owns
this same run. A different issue's event is not a mode exit. -/
theorem firstOwnedModeExit (r : Runner Original) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n m : Nat) (key : EscalationKey) (initial final : Issue) (later : n ≤ m)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (initialCurrent : (timed (r.state n)).current key) (finalCurrent : (timed (r.state m)).current key)
    (found : (world (r.state n)).dispatch.issues key.issue = some initial)
    (changed : (world (r.state m)).dispatch.issues key.issue = some final) (different : final.modeEpoch ≠ initial.modeEpoch) :
    ∃ k, n ≤ k ∧ k < m ∧
      (∀ j, n ≤ j → j ≤ k → RuleRunner.nativeDeciderOwns (r.state j).native.drain (timed (r.state j)) key) ∧
      (DutyFenceAt r key.issue initial.modeEpoch k ∨ ∃ generation, Ownership.Concludes (r.state k) (r.event k) key.issue generation) := by
  obtain ⟨k, before, fromStart, stable, row, after, different⟩ :=
    firstModeChange r n m key.issue initial final later found changed different
  have sameRun := sameCurrentAcross r n m key initialCurrent finalCurrent
  have current (j : Nat) (lo : n ≤ j) (hi : j ≤ k) := sameRun j lo (Nat.le_trans hi (Nat.le_of_lt before))
  have ownsThrough := R9A.boundedModeEpochKeepsNativeOwnership r configured n k key initial.modeEpoch owns current stable
  obtain ⟨old, known, _, _, active, epoch⟩ := ownsThrough k fromStart (Nat.le_refl _)
  have oldEpoch := stable k fromStart (Nat.le_refl _) old known
  have move := Ownership.runPhaseMove r k key.issue ((r.configurationIsImmutable k).trans configured)
  refine ⟨k, fromStart, before, ownsThrough, ?_⟩
  rcases move with ⟨frame, _⟩ | ⟨_, target, label, _⟩ | concluded
  · exact (different ((frame old row known after).1.symm.trans oldEpoch)).elim
  · exact Or.inl ⟨active, epoch.trans oldEpoch, target, label⟩
  · exact Or.inr concluded

#print axioms firstOwnedModeExit

/-- All cuts of the same current run retain the reservation admitted at
the initial cut. Each cut uses its own actual mode generation. -/
theorem sameCurrentKeepsExactReservation (r : Runner Original) (boot : Boots r) (n m : Nat)
    (key : EscalationKey) (res : Admission.Reservation)
    (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (paid : res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply))
    (first : (timed (r.state n)).current key) (last : (timed (r.state m)).current key) :
    ∀ j, n ≤ j → j ≤ m → ∃ epoch, CutoverRunAt (r.state j) key epoch res := by
  have current := sameCurrentAcross r n m key first last
  have stays (d : Nat) : n + d ≤ m → res ∈ (fleet (r.state (n + d))).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state (n + d))).grantReplies res.id = some (.committed reply)) := by
    induction d with
    | zero => intro _; exact ⟨held, paid⟩
    | succ d prior =>
      intro upper
      have before : n + d ≤ m := by omega
      have previous := prior before
      exact currentAdmittedReservationStays r boot (n + d) key res
        (current _ (by omega) before) belongs previous.1 previous.2
  intro j lower upper
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le lower
  obtain ⟨row, known, same, _⟩ := current _ lower upper
  exact ⟨row.modeEpoch, ⟨row, known, same.symm, rfl⟩, (stays d upper).1, belongs⟩

theorem sameCurrentKeepsCutoverReservation (r : Runner Original) (boot : Boots r) (n m : Nat)
    (key : EscalationKey) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (first : (timed (r.state n)).current key) (last : (timed (r.state m)).current key) :
    ∃ res, (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply)) ∧
      ∀ j, n ≤ j → j ≤ m → ∃ epoch, CutoverRunAt (r.state j) key epoch res := by
  obtain ⟨res, held, belongs, paid⟩ := admitted
  exact ⟨res, paid, sameCurrentKeepsExactReservation r boot n m key res held belongs paid first last⟩

#print axioms sameCurrentKeepsExactReservation
#print axioms sameCurrentKeepsCutoverReservation

end Engine.V7.Contracts.Proofs.R9
