package supervise

import "github.com/sjawhar/legion/daemon/internal/runtime"

// its outcome and decides nothing. One rule names an outcome from more than the event the site
// saw: the end of a process that never registered as the session its claim records with no file,
// from which process that was (endOutcome). An outcome is never stored: what ended a failed claim
// is a FailureCause, a different type whose doc says how the two differ, and failureCause is the
// one place a cause is derived from an outcome.
// What charges nothing is an event that says nothing against the agent: a send whose task never
// reached the agent says nothing against it; a provider error is the provider's, which a claim
// counts in a run of its own (Claim.ProviderErrorRun) rather than in
func Charges(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeTransportLost, runtime.OutcomeWorkerEventUnavailable:
		return false
	case runtime.OutcomeNoTurnStarted:
		return true
	case runtime.OutcomeProviderError:
		return false
	case runtime.OutcomeProcessDied:
		return true
	case runtime.OutcomeLaunchFailed:
		return true
	case runtime.OutcomeNeverRegistered:
		return true
	case runtime.OutcomeStalePlugin:
		return true
	case runtime.OutcomeEarlierReleaseProcessEnded:
		return false
	case runtime.OutcomeResumeByAgentUnregistered:
		return false
	default:
		return true
	}
}

func failureCause(o runtime.Outcome) FailureCause {
	switch o {
	case runtime.OutcomeProcessDied:
		return CauseDied
	case runtime.OutcomeLaunchFailed:
		return CauseLaunchRefused
	case runtime.OutcomeNeverRegistered:
		return CauseNeverRegistered
	case runtime.OutcomeStalePlugin:
		return CauseStalePlugin
	case runtime.OutcomeProviderError:
		return CauseProviderError
	}
	return CauseUnrecorded
}
