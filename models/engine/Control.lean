import Engine.ActiveRules
import Engine.Proofs.R12a2.StaleRelease

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts.Proofs.R12a2

/-- The late end of episode 1 must not reopen starts during episode 2. -/
theorem counterexample : StaleCompletionCounterexample activeRules :=
  staleCompletionCausalCounterexample

#print axioms counterexample

end Engine.V7.RuleRunner.Control
