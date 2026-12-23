import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.unsolicitedWorker activeRules := ControlProofs.unsolicitedWorkerCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
