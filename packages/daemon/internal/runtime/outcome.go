package runtime

type Outcome string

const (
	OutcomeUnrecognised               Outcome = ""
	OutcomeWorkerEventUnavailable     Outcome = "worker_event_unavailable"
	OutcomeTransportLost              Outcome = "transport_lost"
	OutcomeProviderError              Outcome = "provider_error"
	OutcomeProcessDied                Outcome = "process_died"
	OutcomeLaunchFailed               Outcome = "launch_failed"
	OutcomeNeverRegistered            Outcome = "never_registered"
	OutcomeStalePlugin                Outcome = "stale_plugin"
	OutcomeEarlierReleaseProcessEnded Outcome = "earlier_release_process_ended"
	OutcomeResumeByAgentUnregistered  Outcome = "resume_by_agent_unregistered"
)

func Outcomes() []Outcome {
	return []Outcome{OutcomeUnrecognised, OutcomeWorkerEventUnavailable, OutcomeTransportLost, OutcomeProviderError,
		OutcomeProcessDied, OutcomeLaunchFailed, OutcomeNeverRegistered, OutcomeStalePlugin,
		OutcomeEarlierReleaseProcessEnded, OutcomeResumeByAgentUnregistered}
}
