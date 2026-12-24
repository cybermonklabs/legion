import Engine.RuleRunner
import Engine.Proofs.R12b.RequestsOriginal

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { request := .dropsTimedOutRetry }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

/-- The certified Original keeps Requests; the selected runner loses the same reply and never retries it. -/
theorem counterexample : Contracts.r12_15_lostAnswerNoRetry activeRules :=
  Proofs.R12b.RetryTrace.missingRetryOfRequests Proofs.R12b.certifiedRequests

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
