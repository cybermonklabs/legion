import Engine.Proofs.R9BDrain.TerminalWriters
import Engine.Proofs.R9BSilent.AdmittedConclusion

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- Coverage reaches either a real installation or the actual terminal
writer; the terminal alternative cannot be discharged by a row change alone. -/
theorem coveredAdmittedDrainOwesCutover (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input)
    (service : Temporal r) (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (n epoch : Nat) (key : EscalationKey) (res : Admission.Reservation) (old target : Mode)
    (current : (timed (r.state n)).current key) (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (phase : IssueDrainPhase (r.state n) key.issue old target)
    (stamped : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch)
    (covers : (∀ j ≥ n, (timed (r.state j)).current key) →
      (∀ j ≥ n, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) →
      ∃ k ≥ n, ∀ j ≥ k,
        (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) key.issue (epoch+1) ∧
        (r.state j).native.dutyDrain.covered (timed (r.state j)) key.issue old (epoch-1)) :
    CutoverOwed r n key := by
  have mode (j : Nat) (after : n ≤ j) : (r.state j).keepsMode (timed (r.state j)) := by
    obtain ⟨first, saved, _, _⟩ := current
    obtain ⟨row, found, _⟩ := Outbox.issueRunEpochAdvances r n key.issue first saved j after
    exact R9A.existingIssueKeepsMode r boot j key.issue row found
  obtain ⟨m, later, window, result⟩ := R9BSilent.coveredAdmittedDrainReachesFirstBreak r boot service.2.1 limits config
    n epoch key res old target current held belongs admitted phase stamped mode covers
  obtain ⟨⟨row, found, same, stamp⟩, _, _⟩ := (window n (Nat.le_refl _) later).1
  refine ⟨row, old, target, res, found, same, held, belongs, phase, stamped.trans stamp.symm,
    m, later, ?_, ?_⟩
  · simpa only [stamp] using window
  · rw [stamp]
    rcases result with compareAndSet | ⟨_, nextRow, newer, _⟩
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
      obtain ⟨run, draining, generation⟩ := window (n+k) later (Nat.le_refl _)
      exact Or.inr (terminalLossSettlesReservation r boot service limits config (n+k) epoch key res live run committed lost
        (fun addr effect queued empty _ => terminalDrainWritesAfterLoss r input boot causal service limits config
          (n+k) epoch key old target ⟨res, run.2.1, belongs, committed⟩ draining generation step addr effect queued empty))

#print axioms coveredAdmittedDrainOwesCutover

end Engine.V7.Contracts.Proofs.R9BDrain
