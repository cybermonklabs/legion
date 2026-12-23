import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.foreignRank activeRules := ControlProofs.foreignRankCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
