package runtime

// Outcome is an event that can charge a claim's budget. The site that learns the fact names
// the outcome, and supervise.Charges decides whether to count it.
type Outcome string

const (
	OutcomeUnrecognised               Outcome = ""
	OutcomeWorkerEventUnavailable     Outcome = "worker_event_unavailable"
	OutcomeTransportLost              Outcome = "transport_lost"
	OutcomeNoTurnStarted              Outcome = "no_turn_started"
	OutcomeProviderError              Outcome = "provider_error"
	OutcomeProcessDied                Outcome = "process_died"
	OutcomeLaunchFailed               Outcome = "launch_failed"
	OutcomeNeverRegistered            Outcome = "never_registered"
	OutcomeStalePlugin                Outcome = "stale_plugin"
	OutcomeEarlierReleaseProcessEnded Outcome = "earlier_release_process_ended"
	OutcomeResumeByAgentUnregistered  Outcome = "resume_by_agent_unregistered"
)

func Outcomes() []Outcome {
	return []Outcome{OutcomeUnrecognised, OutcomeWorkerEventUnavailable, OutcomeTransportLost, OutcomeNoTurnStarted, OutcomeProviderError,
		OutcomeProcessDied, OutcomeLaunchFailed, OutcomeNeverRegistered, OutcomeStalePlugin,
		OutcomeEarlierReleaseProcessEnded, OutcomeResumeByAgentUnregistered}
}
