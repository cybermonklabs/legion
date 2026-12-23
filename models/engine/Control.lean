import Engine.ActiveRules
import Engine.Proofs.R12a.Row07

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

theorem counterexample : activeRules = { gap := .losesGapSnapshot } ∧ r12_07_stopResume :=
  ⟨rfl, Proofs.R12a.row07.2.2⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
