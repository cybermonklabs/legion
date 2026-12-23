import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.staleBase activeRules := ControlProofs.staleBaseCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
