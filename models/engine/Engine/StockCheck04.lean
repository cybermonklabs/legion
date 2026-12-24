import Engine.ActiveRules
import Engine.Proofs.R12a.Row04

namespace Engine.V7.RuleRunner.StockCheck04

open Engine.V7.Contracts.Proofs.R12a

/-- This proof checks the exact configured fork against the branch's selected
rule profile. It does not replace the certified original in the parent. -/
theorem counterexample : ForeignRankCounterexample activeRules :=
  foreignRankSelectedCounterexample

#print axioms counterexample

end Engine.V7.RuleRunner.StockCheck04
