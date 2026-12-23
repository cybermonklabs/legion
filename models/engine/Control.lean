import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.stoppedRetry activeRules := ControlProofs.stoppedRetryCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
