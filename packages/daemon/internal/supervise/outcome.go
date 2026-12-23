package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Charges is the one policy that decides whether an outcome charges the budget its site counts:
// the prompt budget (chargePrompt), the death budget (chargeDeath) or the launch budget
// (relaunchAfterFailure, chargeLaunch). It is one switch over the closed set, one row per member,
// and its default is the row of runtime.OutcomeUnrecognised: an outcome the policy does not
// recognise — the zero value, or a value no member holds — is charged, because a policy that
// waived what it cannot name would make a crash-looping process immortal.
// TestChargesDecidesEveryOutcome holds each row, and TestAnOutcomeThePolicyDoesNotKnowIsCharged
// the default.
//
// What charges nothing is an event that says nothing against the agent: an agent in a turn of its
// own is working, not refusing the work; a prompt that never reached the agent (the transport) was
// no answer of the agent's; and a provider error is
// the provider's, which a claim counts in a run of its own (Claim.ProviderErrorRun) rather than in
// a budget that would fail every claim at once in an outage. The end of a process that never
// registered as the session its claim records with no file says nothing against the agent either
// where that process is one an earlier release started (runtime.OutcomeEarlierReleaseProcessEnded)
// or a resume Oh My Pi made by the session's id (runtime.OutcomeResumeByAgentUnregistered,
// dispatch://INFRA-4108): the first is that release's agent and not the claim's, and the second is
// a resume whose session the pod's launcher cannot look up, so its end cannot tell a session that
// is gone from an agent that failed, and the next try forgets the session (resumeByID).
//
// The guards that are not outcome questions stay at their sites: the lifecycle
// check before a relaunch and before a retirement (checkLaunch), an operator's suspension held
// over a retirement (suspendHeld), the last retirement's fail, and the death budget's state guard
// (chargeDeath).
func Charges(o runtime.Outcome) bool {
	switch o {
	case runtime.OutcomeAgentBusy:
		return false
	case runtime.OutcomePromptRefused:
		return true
	case runtime.OutcomeTransportLost:
		return false
	case runtime.OutcomeNoTurnStarted:
		return true
	case runtime.OutcomeNoTurnRun:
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

func sendOutcome(err error) runtime.Outcome {
	if minted := runtime.RefusalOutcome(err); minted != runtime.OutcomeUnrecognised {
		return minted
	}
	if errors.Is(err, runtime.ErrPromptRefused) {
		return runtime.OutcomeUnrecognised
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
