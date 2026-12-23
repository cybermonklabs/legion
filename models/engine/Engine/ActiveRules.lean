import Engine.RuleRunner
import Engine.Proofs.R12b.GitControl

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { readsGitBeforeSend := true }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

open Contracts Proofs.R12b.GitTrace

/-- The selected runner takes the actual send at revision zero, but cannot
take that same step with only the opaque revision changed. -/
theorem counterexample : ∃ (r : Runner activeRules) (input : InputTrace),
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧ ¬ NoGitRead r := by
  obtain ⟨_, _, _, r, _, script, _, _, _, boot, _, causal, _, _, _, _, _, _, fair,
    _, _, _, _, _, bad⟩ := exactGitReadControl
  exact ⟨r, script, boot, causal, fair, bad⟩

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
