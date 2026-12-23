import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.undeliveredClose activeRules := ControlProofs.undeliveredCloseCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
