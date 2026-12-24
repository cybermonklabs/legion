import Engine.Proofs.R9.R9B
import Engine.Proofs.R12b.ReplayOriginal
import Engine.Proofs.R12b.EarlyWakeScript

namespace Engine.V7.Proofs.R12b

open Contracts EarlyAnswerTrace

theorem certifiedEarlyAnswer : r12_18_earlyAnswer dropsWakeRules := by
  apply earlyAnswerOfReplay
  intro run input boot causal fair
  exact ⟨Contracts.Proofs.R9.certifiedR9BProgress run input boot causal fair,
    originalReplayFrames run input causal⟩

#print axioms certifiedEarlyAnswer

end Engine.V7.Proofs.R12b
