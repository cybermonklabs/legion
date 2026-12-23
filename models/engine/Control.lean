import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.olderCheck activeRules := ControlProofs.olderCheckCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
