import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.answeredWait activeRules := ControlProofs.answeredWaitCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
