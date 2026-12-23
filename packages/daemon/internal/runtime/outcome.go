package runtime

// Outcome is an event that can charge a claim's budget. The site that learns the fact names
// the outcome, and supervise.Charges decides whether to count it.
//
// The set is declared here, below both the stream that mints its members and the supervisor that
// charges them, so the transport depends on no package above it. The set is closed, and Outcomes
// lists it. Its zero value is OutcomeUnrecognised, which is charged, as is every value the set does
// not hold: a policy that waived what it cannot name would make a crash-looping process immortal.
//
// An Outcome is never stored. What ended a failed claim is a supervise.FailureCause, a different
// type whose doc says how the two differ.
type Outcome string

const (
	// OutcomeUnrecognised is the zero value: an event no site named, or a value the set does not
	// hold. It is charged (supervise.Charges).
	OutcomeUnrecognised Outcome = ""
	// OutcomeWorkerEventUnavailable is the daemon's store failing to record the task on the
	// worker lane, before the task was published (ErrWorkerEventUnavailable, supervise's
	// Machine.startSend).
	OutcomeWorkerEventUnavailable Outcome = "worker_event_unavailable"
	// OutcomeTransportLost is a publish that failed before the listener stored the task for the
	// claim's session.
	OutcomeTransportLost Outcome = "transport_lost"
	// OutcomeNoTurnStarted is the bound for the agent's take of a published task running out with
	// no card of it taken (supervise's noTake).
	OutcomeNoTurnStarted Outcome = "no_turn_started"
	// OutcomeProviderError is a turn that ran and ended in the provider's error, read from its
	// producer's turn-outcome report, which is that turn's one record (supervise's
	// unpromptedTurnEnded). The claim counts it in one run of its own.
	OutcomeProviderError Outcome = "provider_error"
	// OutcomeProcessDied is the claim's process found gone while it was live (supervise's died).
	OutcomeProcessDied Outcome = "process_died"
	// OutcomeLaunchFailed is a launch the runtime refused (supervise's launchTries).
	OutcomeLaunchFailed Outcome = "launch_failed"
	// OutcomeNeverRegistered is a process whose agent did not register before its deadline, or
	// registered and never said it was ready (supervise's registrationDeadline). It is a member of
	// its own, beside OutcomeLaunchFailed, because the cause a claim fails under tells the two
	// apart (CauseNeverRegistered, CauseLaunchRefused).
	OutcomeNeverRegistered Outcome = "never_registered"
	// OutcomeStalePlugin is a registration on a plugin contract other than the daemon's own from
	// a process a relaunch onto that contract already started (supervise's staleRegistration). A
	// registration no relaunch was made for is no failure and names no outcome: it is the
	// stale-plugin lane's uncharged relaunch (relaunchStale).
	OutcomeStalePlugin Outcome = "stale_plugin"
	// OutcomeEarlierReleaseProcessEnded is the end of a process an earlier release started for a
	// claim that records a session and no file, whose registration the fence refused: the
	// process died, or its registration deadline passed (the roll edge, supervise's endOutcome).
	// It is a member of its own, beside OutcomeProcessDied and OutcomeNeverRegistered, which name
	// the same ends of any other process, because which process ended is what the policy decides
	// its charge on.
	OutcomeEarlierReleaseProcessEnded Outcome = "earlier_release_process_ended"
	// OutcomeResumeByAgentUnregistered is the end of a start that had Oh My Pi resume by its id
	// the session a claim records with no file (SpawnSpec.ResumeByAgent), whose agent did not
	// register as that session: the process died, or its registration deadline passed
	// (supervise's endOutcome). It is a member of its own for the reason
	// OutcomeEarlierReleaseProcessEnded is.
	OutcomeResumeByAgentUnregistered Outcome = "resume_by_agent_unregistered"
)

// Outcomes is every member of Outcome, in the order they are declared. A member added to the type
// is added here and given a row in supervise.Charges. A fresh slice is returned so that no caller
// can edit the one the next reads.
func Outcomes() []Outcome {
	return []Outcome{OutcomeUnrecognised, OutcomeWorkerEventUnavailable, OutcomeTransportLost, OutcomeNoTurnStarted, OutcomeProviderError,
		OutcomeProcessDied, OutcomeLaunchFailed, OutcomeNeverRegistered, OutcomeStalePlugin,
		OutcomeEarlierReleaseProcessEnded, OutcomeResumeByAgentUnregistered}
}
