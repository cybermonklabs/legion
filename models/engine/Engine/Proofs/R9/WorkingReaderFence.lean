import Engine.Proofs.R9ADelivery.LiveEntry

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Service the exact open duty at any active Working cut. The only
unsettled reader outcome is an actual native fence that still owns this
same open duty. Older start stamps use the shared departure proof. -/
theorem workingReaderOfTypedFenceService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (typed : ∀ n key duty old fence, n ≤ fence → DutyOpen (r.state n) key duty →
      (timed (r.state fence)).current key → DutyOpen (r.state fence) key duty →
      DutyFenceAt r key.issue old fence →
        DeliveryOutcome r (project r input) n key duty ∨ DutyModeDispositionAt r n key duty old fence)
    (n : Nat) (key : EscalationKey) (attempt : Nat) (duty : DutyId)
    (current : (timed (r.state n)).current key) (held : (fleet (r.state n)).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (reader : (world (r.state n)).currentArchitect key attempt) (opened : DutyOpen (r.state n) key duty) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty attempt ∨
      DutyModeDisposition r n key duty := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  rcases R9ADelivery.liveNativeOpenDutySettlesOrFences r input boot causal daemon n key duty attempt
    opened current held reader owns with outcome | departure | ⟨fence, later, target, edge⟩
  · exact Or.inl outcome
  · exact Or.inr (Or.inl departure)
  · have stillCurrent := R9A.noReplacementKeepsCurrent r n key current
      (fun k after replacement => delivered (Or.inr ⟨k, after, Or.inr (Or.inl replacement)⟩)) fence later
    have stillOpen : DutyOpen (r.state fence) key duty := Classical.byContradiction
      (fun closed => delivered (Or.inr ⟨fence, later, Or.inr (Or.inr closed)⟩))
    rcases typed n key duty _ fence later opened stillCurrent stillOpen
      ⟨edge.1, edge.2.1, target, edge.2.2⟩ with outcome | disposition
    · exact Or.inl outcome
    · exact Or.inr (Or.inr ⟨_, fence, disposition⟩)

#print axioms workingReaderOfTypedFenceService

end Engine.V7.Contracts.Proofs.R9
