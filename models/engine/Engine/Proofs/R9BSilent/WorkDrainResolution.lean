import Engine.Proofs.R9.DrainEnable
import Engine.Proofs.R9.DrainConclusionFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6
open NativeDutyDrain (Debt)

/-- An open work duty with the same source and nudge as at the fence can be
proposed for the next owner at a quiet cut of the exact frozen native drain. -/
theorem workCarryOffered (s : RuleRunner.State) (issue epoch id : Nat)
    (target : OpaqueModeDrain.Mode) (debt : Debt)
    (configured : s.native.limits.isSome)
    (live : (s.native.drain.ledger s.fleet issue).process ≠ .crashed)
    (generation : (s.native.drain.ledger s.fleet issue).epoch = epoch + 1)
    (draining : (s.native.drain.ledger s.fleet issue).phase = .draining .a2 target)
    (quiet : s.native.pendingInput = none)
    (frozen : s.native.dutyDrain.growingCuts (issue, epoch) = none)
    (snapshot : s.native.dutyDrain.snapshots (issue, epoch, .work id) = some debt)
    (openDuty : NativeDutyDrain.eligible s.fleet issue (.work id) = some debt)
    (noFinal : s.native.dutyDrain.dispositions (issue, epoch, .work id) = none)
    (noProposal : s.native.dutyDrain.proposals (issue, epoch, .work id) = none) :
    let e : RuleRunner.Event := .dutyDrain issue epoch (.work id) ⟨debt, .carry⟩
    ∃ t, RuleRunner.Step Original s .dispatch e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ DutyDispositionSelects issue epoch (.work id) s e := by
  have allowed : s.dutyDrainMayRecord issue epoch (.work id) ⟨debt, .carry⟩ :=
    ⟨configured, live, generation, noFinal, target, draining, Or.inl ⟨noProposal,
      .carry debt debt ((NativeDutyDrain.State.frozenCut frozen).trans snapshot) openDuty
        ⟨rfl, rfl, rfl, fun _ eq => eq⟩⟩⟩
  exact ⟨_, .dutyDrain _ _ _ _ _ allowed,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])), _, rfl, allowed⟩

#print axioms workCarryOffered

end Engine.V7.Contracts.Proofs.R9BSilent
