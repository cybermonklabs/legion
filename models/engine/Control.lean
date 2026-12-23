import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.skippedStart activeRules := ControlProofs.skippedStartCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
