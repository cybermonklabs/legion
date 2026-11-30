package api

// 20261130095336 step-verdicts: the agent of each review step of an issue's task sends its verdict
// to the daemon, which decides the review round and is read by the daemon's writer of the required
// check `legion-verdict` (spec R4, R5). Four requests a plugin sends change, and no answer:
//
//   - `POST /legion/v1/handoff/complete`: a reviewer's completion names `verdict`, `approve` (the
//     head may merge) or `changes` (the head needs changes), and `commit`, the head it reviewed. A
//     reviewer's completion with another word is refused `400 REVIEWER_VERDICT_REQUIRED`, and a
//     review step's verdict that names no commit `400 VERDICT_COMMIT_REQUIRED`; one with no
//     verdict is its technical handoff, taken as before. The workflow takes a verdict only from the
//     claim the step's record names (`403 VERDICT_CALLER_FORBIDDEN`, unspent). The tester keeps
//     `pass` and `fail`. Every other
//     role's verdict is refused `400 VERDICT_ROLE_FORBIDDEN` with a sentence that names who sends
//     which word. A reviewer whose claim is served at a contract below this entry (staleClaim)
//     knows the tester's words alone, so its `pass` is taken as `approve` and its `fail` as
//     `changes`, and its refusal names those two words as the verdict they are taken as
//     (reviewerVerdictOf).
//   - `POST /legion/v1/review-verdict`, new: `api.ReviewVerdictRequest` (`grantId`, `verdict`,
//     `approve` or `changes`, `commit`, `issue`, optional, and `summary`), the verdict of the agent
//     of a review step that has passed on the head its pull request moved to after it: the
//     reviewer, or the architect that ran the owner's acceptance, which names the child `issue`
//     it is for. It answers the empty object (AnswerEmptyObject), and refuses `403
//     VERDICT_CALLER_FORBIDDEN` for a controller's grant or a claim the record names the agent of no
//     review step of the task, `400 REVIEWER_VERDICT_REQUIRED`, `400 VERDICT_COMMIT_REQUIRED`, `404
//     ISSUE_NOT_FOUND`, `409 VERDICT_NOT_PAST_REVIEW` for a step that has not passed, `409
//     VERDICT_HEAD_NOT_CURRENT` for a commit that is not the head the daemon's record holds, and
//     `409 TREE_LINGERING`. Each refusal records nothing.
//   - `POST /legion/v1/signoff` and an architect's `POST /legion/v1/phase/backward` out of
//     accepting take `commit`, optional: the head the owner accepts or sends back, its acceptance's
//     `approve` or `changes` there, which the workflow takes only where it is the pull request's
//     current head (`409 VERDICT_HEAD_NOT_CURRENT`, changing nothing) and, as before, only from the
//     issue's own architect or one above that owns it (`403 ISSUE_NOT_OWNED`). A plugin below this entry
//     names none, and the daemon records its acceptance at the current head.
//
// The new route answers the empty object, an answer older than it, so this entry adds the route to
// that answer's routes and adds no answer, no key of the state and no value of an enumerated
// field: no caller of an older contract is served anything new, and a plugin below this entry does
// not offer the operation. Its request record starts at this entry: its fixture holds it (`routes`
// of `packages/contracts/fixtures/daemon-api/contracts/20261130095336_step-verdicts.json`), and its
// test row gives the route's request type (`requests` of contract_20261130095336_step-verdicts_test.go).
//
// stepVerdictsContract is the id of this entry (contract_<id>_<slug>.go), the UTC second its author
// made it, which the build's order turns into the entry's number. Code that compares a caller's
// contract with this entry reads entryNumber(stepVerdictsContract).
const stepVerdictsContract = 20261130095336

func init() {
	registerEntry(contractEntry{
		id: stepVerdictsContract, slug: "step-verdicts",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{
			"POST /legion/v1/review-verdict",
		}}},
	})
}
