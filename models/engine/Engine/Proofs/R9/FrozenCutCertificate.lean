import Engine.Proofs.R9.LateDrainCausal

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The witness is the precise issue run whose reservation remains held. -/
def FrozenCutTrigger {rules : Rules} (r : Runner rules) (_ : Boundary) (n : Nat)
    (key : EscalationKey) : Prop :=
  key = ⟨0, 0⟩ ∧ r.event n = .drain (.fence key.issue .a1)

def FrozenCutConclusion {rules : Rules} (r : Runner rules) (_ : Boundary) (n : Nat)
    (key : EscalationKey) : Prop := CutoverOwed r (n + 7) key

def FrozenCutStrands {rules : Rules} (r : Runner rules) (b : Boundary) (_ : Nat)
    (_ : EscalationKey) : Prop := ¬ r9B r b

/-- The paired schedules supply the exact rule control. The positive
universal field comes separately from certification of Original, not
from treating its one concrete run as a universal implication. -/
theorem frozenCutExactControl (merge : OpaqueMerge.State) (certified : CertifiedOriginal Temporal r9B) :
    ExactControl growing @r9B true @FrozenCutTrigger @FrozenCutConclusion @FrozenCutStrands := by
  obtain ⟨fault, good, bad, goodBoot, badBoot, goodInput, badInput, originalUntil, arrivals, causal,
    state, labels, goodTemporal, badTemporal, goodFence, badFence, concludes, strands⟩ :=
    pairedFrozenLateDutyControl merge
  exact ⟨fault, certified, good, bad, frozenLateInputs, frozenLateInputs, 4, ⟨0, 0⟩,
    goodBoot, badBoot, goodInput, badInput, originalUntil, arrivals, causal, state, labels, goodTemporal, badTemporal,
    ⟨rfl, goodFence⟩, ⟨rfl, badFence⟩, concludes, strands,
    certified good frozenLateInputs goodBoot goodInput goodTemporal, strands⟩

#print axioms frozenCutExactControl

end Engine.V7.Contracts.Proofs.R9
