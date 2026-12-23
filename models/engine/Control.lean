import Engine.ActiveRules
import Engine.Proofs.R12a.WakeFair

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample (original : R9B) :
    activeRules = { fleet := .dropsWake } ∧ r12_02_answerWithoutArchitect ∧
      r12_02_replaceDuringWait { fleet := .replacesPersonWait } ∧
      r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } :=
  ⟨rfl, (Proofs.R12a.PersonWaitTape.row02OfR9B original).2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
