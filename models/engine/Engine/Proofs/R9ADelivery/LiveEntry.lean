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
  have ownerAtEntry := owner
  obtain ⟨row, found, _, _, _, alignment⟩ := ownerAtEntry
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

/-- The active-native entry passes only an exact, still-owed duty
to the typed switch proof. Replaced runs and closed duties need no
invented disposition. -/
theorem liveNativeEntryOfTypedFenceService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (typed : ∀ n key duty old fence, n ≤ fence → DutyOpen (r.state n) key duty →
      (timed (r.state fence)).current key → DutyOpen (r.state fence) key duty →
      DutyFenceAt r key.issue old fence →
      DeliveryOutcome r (project r input) n key duty ∨ DutyModeDispositionAt r n key duty old fence)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id : SessionId)
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty id ∨
      DutyModeDisposition r n key duty := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  rcases liveNativeEntrySettlesOrFences r input boot causal daemon n key duty id first reader native with
    settled | departed | ⟨fence, later, target, actual⟩
  · exact Or.inl settled
  · exact Or.inr (Or.inl departed)
  · have current := R9A.noReplacementKeepsCurrent r n key first.1.2.1
      (fun m after exit => delivered (Or.inr ⟨m, after, Or.inr (Or.inl exit)⟩)) fence later
    have opened : DutyOpen (r.state fence) key duty := Classical.byContradiction
      (fun missing => delivered (Or.inr ⟨fence, later, Or.inr (Or.inr missing)⟩))
    rcases typed n key duty _ fence later first.1.1 current opened
      ⟨actual.1, actual.2.1, target, actual.2.2⟩ with outcome | recorded
    · exact Or.inl outcome
    · exact Or.inr (Or.inr ⟨_, fence, recorded⟩)

#print axioms liveNativeEntryOfTypedFenceService

end Engine.V7.Contracts.Proofs.R9ADelivery
