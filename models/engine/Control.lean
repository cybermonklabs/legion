import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.request activeRules := ControlProofs.requestCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
