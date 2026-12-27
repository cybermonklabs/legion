package supervise

import "github.com/sjawhar/legion/daemon/internal/runtime"

func Charges(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeTransportLost, runtime.OutcomeWorkerEventUnavailable:
		return false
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
