package api

import "github.com/sjawhar/legion/daemon/internal/phase"

// 20261222155458 awaiting-inclusion: the state (including its observed view) and issue record
// serve `phase: awaiting_inclusion` for a bound child whose passed work has not been included
// in its containing merge. The child has no admission slot and no worker runs for this phase.
// A caller whose contract predates this entry reads `phase: held` instead. The existing
// withoutUnadmittedPhases strip reads the enum's arrival here and uses phaseStandIn; there is
// no new strip. `heldFrom` and the architect, worker and token-keyed claim views' pending-task
// phases accept the shared phase enum, though the daemon queues no task for this phase.
const awaitingInclusionContract = 20261222155458

func init() {
	registerEntry(contractEntry{
		id: awaitingInclusionContract, slug: "awaiting-inclusion",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "phase", values: awaitingInclusionPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "heldFrom", values: awaitingInclusionPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "architect.pendingTask.phase", values: awaitingInclusionPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.pendingTask.phase", values: awaitingInclusionPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "claims.*.claim.pendingTask.phase", values: awaitingInclusionPhase},
		},
	})
}

var awaitingInclusionPhase = []EnumeratedValue{{Value: string(phase.AwaitingInclusion), Since: awaitingInclusionContract}}
