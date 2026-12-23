import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.epochRetirement activeRules := ControlProofs.epochRetirementCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
