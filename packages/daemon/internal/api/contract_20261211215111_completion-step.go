package api

import "github.com/sjawhar/legion/daemon/internal/phase"

// 20261211215111 completion-step: the claimed issue record adds optional completionStep,
// {task, position, phase}, for the stored claim whose run runs a step again beside its task's
// merge (completionPosition.besideMerge, record.MergeRerunRun). describeCompletion writes the
// task, the run's step position and its phase from the same snapshot as completionPhase. The
// task still stands at its merge: no issue or task standing changes, and this descriptor grants
// no completion authority. Global state, unclaimed records and claims running no such run omit
// it. The completion route's selection and fences do not change.
//
// The shared handoff_complete client uses the named task's branch and working copy, and this
// step's phase, instead of looking for the tester or reviewer among tasks whose current agent
// is the merger (packages/pi-shared/src/handoff-record.ts, stepCopy). Without the descriptor it
// keeps its existing task lookup. packages/contracts/src/legion-api.ts mirrors the object.
//
// Older strict readers receive no completionStep: withoutCompletionStep removes the whole
// object below this entry, following the caller's stated contract or existing pod placement.
// completionStep.phase is enumerated on state and issue-record through withIssueRecordRows.
// Its frozen values are testing, reviewing and step: a testing or review step attests, including
// a deployment-defined role (plan.AttestingStep), but owner acceptance does not. A later phase
// arrives at its own entry, not through phase.All.
const completionStepContract = 20261211215111

func init() {
	registerEntry(contractEntry{
		id: completionStepContract, slug: "completion-step",
		bands: []stateNarrowing{
			{contract: completionStepContract, issue: withoutCompletionStep, dropped: "the issues' completionStep"},
		},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: issueKeyPath + "completionStep.phase", Values: completionStepPhases},
		},
	})
}

var completionStepPhases = valuesFrom(completionStepContract, phase.Testing, phase.Reviewing, phase.Step)

// withoutCompletionStep changes only its value copy, never the source's record or descriptor.
func withoutCompletionStep(issue Issue) (Issue, bool) {
	moved := issue.CompletionStep != nil
	issue.CompletionStep = nil
	return issue, moved
}
