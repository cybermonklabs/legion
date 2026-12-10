package api

// POST /legion/v1/steps/complete lets only an issue's own architect report its
// owner-keyed step or rated retro. grantId, issue, step, task, run and summary
// are required. Explicit step 0 names retro and run 0 names an uncounted run.
// Wrong owners and stale runs record nothing, including a carried PR read.
// Owner acceptance keeps the existing sign-off and return rules. Success is {}.
const completeStepContract = 20261208191510

func init() {
	registerEntry(contractEntry{id: completeStepContract, slug: "complete-step",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/steps/complete"}}},
	})
}
