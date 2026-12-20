package runtime

import "errors"

// Outcome is one event that may charge a claim's budget: a prompt the agent refused or never
// turned, a process that died, a launch that failed. It is minted where the daemon learns the
// fact — for an answer of the agent's, by the package that read the frame (internal/stream),
// from the frame's machine-readable code and never from its words — and the supervisor decides on
// the member alone. Whether an outcome charges a budget is supervise.Charges's alone.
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
	// hold. A prompt refusal that carries no code is this, as internal/stream mints it
	// (stream.PromptRefusalOutcome) — Oh My Pi's busy sentence with no code among them, since its
	// words are not read — and so is a prompt refusal whose error carries no minted member
	// (supervise's sendOutcome). Such a refusal is charged unless the supervisor reads it as the
	// agent's busy answer from what it knows besides the words (supervise's agentRefusalOutcome).
	OutcomeUnrecognised Outcome = ""
	// OutcomeAgentBusy is the agent answering that it is in a turn of its own, which it says by the
	// code its answer carries (shimwire.CodeSessionBusy): Oh My Pi's refusal, and the Claude Code
	// bridge's, read by internal/stream before the prompt's acknowledgement, after it, or as a
	// result that ran no turn. A refusal that says it in words alone is not this as the stream
	// mints it. Any refusal of a prompt, and any result that ran no turn, is this also when the
	// daemon's own record holds the claim in a turn, or the agent says it is streaming when asked
	// (supervise's agentRefusalOutcome). The pinned Oh My Pi gives the busy code for a prompt that
	// meets another prompt in flight, and not for one that meets a run the agent started itself:
	// that one it holds with no answer until the run ends, so the send's wait can run out
	// (OutcomeTransportLost). An earlier worker image's Oh My Pi refuses that prompt busy instead.
	OutcomeAgentBusy Outcome = "agent_busy"
	// OutcomePromptRefused is the agent refusing a prompt with a code other than the busy one — a
	// provider that rejected before any turn began, an agent that will not take the work.
	// internal/stream mints it from the same frame.
	OutcomePromptRefused Outcome = "prompt_refused"
	// OutcomeAdoptionRefused is the shim refusing to adopt the working copy (ErrAdoptRefused),
	// which internal/stream mints on its refusal of that command.
	OutcomeAdoptionRefused Outcome = "adoption_refused"
	// OutcomeStartAtRefused is the shim refusing to start the working copy at the issue's branch
	// (ErrStartAtRefused), which internal/stream mints on its refusal of that command. It charges
	// nothing (supervise.Charges): what it waits for is a person's or the owning architect's act on
	// the branch or on the working copy's work, and a charge that failed the claim would not wait
	// for that act.
	OutcomeStartAtRefused Outcome = "start_at_refused"
	// OutcomeIdentityUnavailable is the daemon failing to mint the role's GitHub App identity
	// before any frame left (ErrIdentityUnavailable, supervise's Machine.adopt).
	OutcomeIdentityUnavailable Outcome = "identity_unavailable"
	// OutcomeBranchStartMarkUnavailable is the daemon's store failing to read or to write the
	// issue's mark that its generation's start of the working copy at the branch ran, before any
	// prompt left (ErrBranchStartMarkUnavailable, supervise's Machine.branchStarted and
	// Machine.markBranchStarted).
	OutcomeBranchStartMarkUnavailable Outcome = "branch_start_mark_unavailable"
	// OutcomeTransportLost is a send that failed with no answer from the agent: a closed
	// connection, no answer within the RPC timeout, a frame lost on the way (sendOutcome).
	OutcomeTransportLost Outcome = "transport_lost"
	// OutcomeNoTurnStarted is the wait for an acknowledged prompt's turn running out with no turn
	// started (supervise's noTurn).
	OutcomeNoTurnStarted Outcome = "no_turn_started"
	// OutcomeNoTurnRun is a prompt result that ran no turn and whose code names no turn of the
	// agent's own, which internal/stream mints from the result's frame (stream.PromptResult).
	OutcomeNoTurnRun Outcome = "no_turn_run"
	// OutcomePromptAborted is a prompt result that ran no turn because an abort dropped the prompt
	// before Oh My Pi admitted it (agentInvoked false, status aborted, shimwire.PromptStatusAborted),
	// which internal/stream mints from the result's frame. The agent never read the prompt and
	// refused nothing, so it is a member of its own beside OutcomeNoTurnRun, which the policy
	// charges, and the task it answers goes again (supervise's promptResulted).
	OutcomePromptAborted Outcome = "prompt_aborted"
	// OutcomeProviderError is a turn that ran and ended in the provider's error: a prompt's turn,
	// read from the result's AgentInvoked and its error object (supervise's providerErrored), and a
	// turn that ran no prompt of the daemon's, read from its producer's turn-outcome report, which
	// is that turn's one record (supervise's unpromptedTurnEnded). Both are one kind of end, which
	// the claim counts in one run of its own (dispatch://INFRA-4508).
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
	return []Outcome{OutcomeUnrecognised, OutcomeAgentBusy, OutcomePromptRefused, OutcomeAdoptionRefused,
		OutcomeStartAtRefused, OutcomeIdentityUnavailable, OutcomeBranchStartMarkUnavailable,
		OutcomeTransportLost, OutcomeNoTurnStarted, OutcomeNoTurnRun, OutcomePromptAborted, OutcomeProviderError,
		OutcomeProcessDied, OutcomeLaunchFailed, OutcomeNeverRegistered, OutcomeStalePlugin,
		OutcomeEarlierReleaseProcessEnded, OutcomeResumeByAgentUnregistered}
}

// RefusalOutcome is the member the error in err's chain that minted one carries — the stream's
// refusal of a prompt, of an adoption or of a start at the branch (stream.RefusedError) — or
// OutcomeUnrecognised when none does, as runtime/fake's refusal does not. It reads the member and
// never the refusal's words (RefusalReason).
func RefusalOutcome(err error) Outcome {
	var minted interface{ RefusalOutcome() Outcome }
	if errors.As(err, &minted) {
		return minted.RefusalOutcome()
	}
	return OutcomeUnrecognised
}
