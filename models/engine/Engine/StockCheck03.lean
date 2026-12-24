import Engine.ActiveRules
import Engine.Proofs.R12a.CloseControl

namespace Engine.V7.RuleRunner.StockCheck03

open Engine.V7.Contracts

theorem counterexample : activeRules = { fleet := .refusesReadyClose } ∧ r12_03_forceRefusal :=
  ⟨rfl, Proofs.R12a.exactForcedClose⟩

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck03
