package runtime

import "errors"

type Outcome string

const (
	OutcomeUnrecognised               Outcome = ""
	OutcomeAgentBusy                  Outcome = "agent_busy"
	OutcomePromptRefused              Outcome = "prompt_refused"
	OutcomeWorkerEventUnavailable     Outcome = "worker_event_unavailable"
	OutcomeTransportLost              Outcome = "transport_lost"
	OutcomeNoTurnStarted              Outcome = "no_turn_started"
	OutcomeNoTurnRun                  Outcome = "no_turn_run"
	OutcomeProviderError              Outcome = "provider_error"
	OutcomeProcessDied                Outcome = "process_died"
	OutcomePodFailed                  Outcome = "pod_failed"
	OutcomeLaunchFailed               Outcome = "launch_failed"
	OutcomeNeverRegistered            Outcome = "never_registered"
	OutcomeStalePlugin                Outcome = "stale_plugin"
	OutcomeEarlierReleaseProcessEnded Outcome = "earlier_release_process_ended"
	OutcomeResumeByAgentUnregistered  Outcome = "resume_by_agent_unregistered"
)

func Outcomes() []Outcome {
	return []Outcome{OutcomeUnrecognised, OutcomeAgentBusy, OutcomePromptRefused, OutcomeWorkerEventUnavailable,
		OutcomeTransportLost, OutcomeNoTurnStarted, OutcomeNoTurnRun, OutcomeProviderError,
		OutcomeProcessDied, OutcomePodFailed, OutcomeLaunchFailed, OutcomeNeverRegistered, OutcomeStalePlugin,
		OutcomeEarlierReleaseProcessEnded, OutcomeResumeByAgentUnregistered}
}

func RefusalOutcome(err error) Outcome {
	var minted interface{ RefusalOutcome() Outcome }
	if errors.As(err, &minted) {
		return minted.RefusalOutcome()
	}
	return OutcomeUnrecognised
}
