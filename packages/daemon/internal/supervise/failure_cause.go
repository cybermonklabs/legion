package supervise

import (
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func Charges(o runtime.Outcome) bool {
	if agentAnswered(o) {
		return false
	}
	switch o {
	case runtime.OutcomeWorkerEventUnavailable:
		return false
	case runtime.OutcomeTransportLost:
		return false
	case runtime.OutcomeNoTurnStarted:
		return true
	case runtime.OutcomeProviderError:
		return false
	case runtime.OutcomeProcessDied:
		return true
	case runtime.OutcomePodFailed:
		return false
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

func agentAnswered(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeAgentBusy, runtime.OutcomePromptRefused, runtime.OutcomeUnrecognised, runtime.OutcomeNoTurnRun:
		return true
	}
	return false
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
