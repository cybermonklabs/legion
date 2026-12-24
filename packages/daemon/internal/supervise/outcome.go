package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func Charges(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeAgentBusy:
		return false
	case runtime.OutcomePromptRefused:
		return false
	case runtime.OutcomeWorkerEventUnavailable:
		return false
	case runtime.OutcomeTransportLost:
		return false
	case runtime.OutcomeNoTurnStarted:
		return true
	case runtime.OutcomeNoTurnRun:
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

func sendOutcome(err error) runtime.Outcome {
	if minted := runtime.RefusalOutcome(err); minted != runtime.OutcomeUnrecognised {
		return minted
	}
	switch {
	case errors.Is(err, runtime.ErrPromptRefused):
		return runtime.OutcomeUnrecognised
	case errors.Is(err, runtime.ErrWorkerEventUnavailable):
		return runtime.OutcomeWorkerEventUnavailable
	}
	return runtime.OutcomeTransportLost
}

func agentAnswered(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeAgentBusy, runtime.OutcomePromptRefused, runtime.OutcomeUnrecognised:
		return true
	}
	return false
}

func (m *Machine) agentRefusalOutcome(ctx context.Context, o runtime.Outcome) runtime.Outcome {
	switch o {
	case runtime.OutcomeUnrecognised, runtime.OutcomePromptRefused, runtime.OutcomeNoTurnRun:
	default:
		return o
	}
	if m.claim.State == StateWorking {
		return runtime.OutcomeAgentBusy
	}
	if conn, connected := m.deps.Conns.Conn(m.claim.Token); connected {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			return runtime.OutcomeAgentBusy
		}
	}
	return o
}
