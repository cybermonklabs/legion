package api

// POST /legion/v1/steps/complete lets only an issue's own architect report its
// owner-keyed step or rated retro. grantId, issue, step, task, run and summary
// are required. Explicit step 0 names retro and run 0 names an uncounted run.
// Wrong owners and stale runs record nothing, including a carried PR read.
// Owner acceptance keeps the existing sign-off and return rules. Success is {}.
// INVALID_COMMIT (400) refuses a commit that is not a full lower-case SHA.
// OWNER_STEP_WAITS_FOR_MERGE_FORWARD (409) refuses the owner's report while that owner's
// outstanding merge-forward ask is owed at its step. Acceptance fail also retains BACKWARD_REFUSED
// for a move its task cannot make, and the backward-reason refusals. Each refusal records nothing.
// An after-close retro ended by bound, todo or return answers RETRO_NOT_OPEN, naming its end.
// A replay after its own report answers HANDOFF_ALREADY_RECORDED, not OWNER_STEP_NOT_RUNNING.
// A report naming another task, place or run still answers OWNER_STEP_NOT_RUNNING.
const completeStepContract = 20261208191510

func init() {
	registerEntry(contractEntry{id: completeStepContract, slug: "complete-step",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/steps/complete"}}},
	})
}
