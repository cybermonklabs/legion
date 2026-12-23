import Engine.Proofs.R9ADelivery.FreshDelivery
import Engine.Proofs.R9ADelivery.StaleReader
import Engine.Proofs.R9ADelivery.InitialDrain

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- At an active native first-executable cut, the architect has either
its current native stamp or a strictly older one. Fair service of this
reader discharges delivery or preserves its debt at actual departure;
only a real fence leaves a switch obligation. -/
theorem liveNativeEntrySettlesOrFences (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id : SessionId)
    (first : FirstExecutable r n key duty)
    (reader : (world (r.state n)).currentArchitect key id)
    (owner : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty id ∨
      ∃ m ≥ n, ∃ target, IssueFenceAt r key.issue
        ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target := by
  obtain ⟨ticket, stored, sameKey, sameRole⟩ :=
    R9A.attemptTicketMatches r boot n id ⟨key, .architect, .running⟩ reader.2
  change ticket.key = key at sameKey
  change ticket.role = .architect at sameRole
  obtain ⟨authored, earlier, original, authoredRow, _, stamped⟩ :=
    storedTicketHasNativeStamp r input boot causal n id ticket stored
  rw [sameKey] at authoredRow stamped
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  obtain ⟨row, found, _, _, _, alignment⟩ := owner
  obtain ⟨current, currentAt, monotone⟩ := R9.issueModeEpochNeverBackwards r input.limits configured
    authored key.issue original authoredRow n (Nat.le_of_lt earlier)
  have identical := Option.some.inj (currentAt.symm.trans found)
  subst current
  rw [← alignment] at monotone
  rcases Nat.eq_or_lt_of_le monotone with exactEpoch | stale
  · rw [exactEpoch] at stamped
    rcases nativeReaderDeliveryOrDepartureOrFence r input boot causal daemon n key duty id first.1.2.1
      reader owner first.1.2.2.1 first.1.1 stamped with delivered | departed | ⟨fence, later, _, actual⟩
    · exact Or.inl delivered
    · exact Or.inr (Or.inl departed)
    · exact Or.inr (Or.inr ⟨fence, later, actual⟩)
  · exact staleNativeDepartureOrFence r input boot causal daemon n key duty id original.modeEpoch ticket
      first.1.1 first.1.2.2.1 first.1.2.1 reader owner stored sameKey sameRole stamped stale

#print axioms liveNativeEntrySettlesOrFences

end Engine.V7.Contracts.Proofs.R9ADelivery
