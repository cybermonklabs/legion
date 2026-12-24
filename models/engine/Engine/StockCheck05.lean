import Engine.ActiveRules
import Engine.Proofs.R12a.Row05SelfPass

namespace Engine.V7.RuleRunner.StockCheck05

open Engine.V7.Contracts

theorem counterexample : r12_05_selfPass activeRules :=
  Proofs.R12a.exactSelfPass

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck05
