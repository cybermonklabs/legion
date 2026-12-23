import Engine.Proofs.R9BDrain.TerminalSettlement
import Engine.Proofs.R9BSilent.AdmittedConclusion

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- Coverage reaches either a real installation or the actual terminal
writer; the terminal alternative cannot be discharged by a row change alone. -/
theorem coveredAdmittedDrainOwesCutover (r : Runner Original) (boot : Boots r)
    (service : Temporal r) (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (n epoch : Nat) (key : EscalationKey) (res : Admission.Reservation) (old target : Mode)
    (current : (timed (r.state n)).current key) (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (phase : IssueDrainPhase (r.state n) key.issue old target)
    (stamped : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch)
    (mode : ∀ j ≥ n, (r.state j).keepsMode (timed (r.state j)))
    (covers : (∀ j ≥ n, (timed (r.state j)).current key) →
      (∀ j ≥ n, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) →
      ∃ k ≥ n, ∀ j ≥ k,
        (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) key.issue (epoch+1) ∧
        (r.state j).native.dutyDrain.covered (timed (r.state j)) key.issue old (epoch-1))
    (writes : ∀ m ≥ n,
      (∀ j, n ≤ j → j ≤ m → CutoverRunAt (r.state j) key epoch res ∧
        IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch) →
      TerminalStepAt (r.state m) (r.state (m+1)) (r.owner m) (r.event m) key →
      ∀ addr effect,
        let rows := (r.state m).native.drain.rows key.issue
        rows.effects addr = some effect → rows.dispositions addr = none → effect.kind ≠ .mergeAuthorization →
        ∃ k > m, ∃ disposition,
          let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
          ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
          (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
            (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
          ((r.state (k+1)).native.drain.rows key.issue).dispositions addr = some disposition ∧
          (disposition = .completed → ∃ stamp, rows.receipts addr = some stamp)) :
    CutoverOwed r n key := by
  obtain ⟨m, later, window, result⟩ := R9BSilent.coveredAdmittedDrainReachesFirstBreak r boot service.2.1 limits config
    n epoch key res old target current held belongs admitted phase stamped mode covers
  obtain ⟨⟨row, found, same, stamp⟩, _, _⟩ := (window n (Nat.le_refl _) later).1
  refine ⟨row, old, target, res, found, same, held, belongs, phase, stamped.trans stamp.symm,
    m, later, ?_, ?_⟩
  · simpa only [stamp] using window
  · rw [stamp]
    rcases result with compareAndSet | ⟨after, nextRow, newer, _⟩
    · exact Or.inl compareAndSet
    · have liveThrough (k : Nat) (upper : n + k ≤ m) :
          (timed (r.state (n+k))).current key ∧
          (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (n+k))).grantReplies res.id = some (.committed grant)) := by
        induction k with
        | zero => exact ⟨current, admitted⟩
        | succ k prior =>
          obtain ⟨live, committed⟩ := prior (by omega)
          have run := (window (n+k) (by omega) (by omega)).1
          have next := (R9.currentAdmittedReservationStays r boot (n+k) key res live belongs run.2.1 committed).2
          refine ⟨?_, next⟩
          rcases R9.currentOrLaterRunEpoch r (n+k) key live with active | ⟨x, saved, changed⟩
          · exact active
          · obtain ⟨⟨y, lookup, same, _⟩, _, _⟩ := (window (n+k+1) (by omega) upper).1
            have eq := Option.some.inj (saved.symm.trans lookup)
            subst x
            rw [same] at changed
            exact (Nat.lt_irrefl _ changed).elim
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
      obtain ⟨live, committed⟩ := liveThrough k (Nat.le_refl _)
      have lost : ¬ (timed (r.state (n+k+1))).current key := by
        rintro ⟨x, stored, identifies, _⟩
        have same := Option.some.inj (nextRow.symm.trans stored)
        subst x
        rw [← identifies] at newer
        exact Nat.lt_irrefl _ newer
      have step := terminalOfCurrentLoss r (n+k) key live lost
      exact Or.inr (terminalLossSettlesReservation r boot service limits config (n+k) epoch key res live
        (window (n+k) later (Nat.le_refl _)).1 committed lost (writes _ later window step))

#print axioms coveredAdmittedDrainOwesCutover

end Engine.V7.Contracts.Proofs.R9BDrain
