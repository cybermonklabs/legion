package api

// 20261130015656 side-reviews: the project's controller gets two routes for a side review of a
// pull request that no Legion issue owns, on a repository whose `verdict_repositories` entry sets
// `side_reviews: true`. `POST /legion/v1/pull-request-reviewer` takes `api.PullRequestReviewerRequest`
// (`grantId`, `repository`, `number`, `head`, `session`) and records `session`, the session of a
// running reviewer claim of the project, as the reviewer of that pull request at that head; a later
// naming of another session at the same head stands over it. `POST
// /legion/v1/pull-request-verdict` takes `api.PullRequestVerdictRequest` (the same keys and
// `verdict`, `approve` or `changes`) and records the verdict the controller relays from that
// reviewer, which the daemon's writer of the required check `legion-verdict` reads as the verdict on
// that head. Both take a grant the controller's registered session minted alone, an open pull
// request no Legion issue owns at the head GitHub shows it at now, on such a repository, and refuse
// every other call `403 VERDICT_CALLER_FORBIDDEN`; the naming refuses a session that is no running
// reviewer `409 VERDICT_REVIEWER_NOT_LIVE`, and the verdict a session the controller did not name
// for that pull request and head `403 VERDICT_REVIEWER_NOT_NAMED` and a word that is no reviewer's
// verdict `400 REVIEWER_VERDICT_REQUIRED`. A repository name that is not `owner/name` is `400
// INVALID_REPOSITORY`; a read of the pull request whose token cannot be minted is `502
// GITHUB_TOKEN_FAILED`, GitHub's refusal of the read, a 403 that is no rate limit, `502
// GITHUB_READ_REFUSED`, its rate limit `503 GITHUB_RATE_LIMITED` with its `Retry-After`, and any
// other failed read, a 401 among them, `502 PULL_REQUEST_READ_FAILED`. Each refusal records
// nothing. Both answer the empty object the fact routes answer (AnswerEmptyObject), an answer older
// than them, so this entry adds them to that answer's routes and adds no answer, no key of the
// state and no value of an enumerated field: no caller of an older contract is served anything
// new, and a plugin below this entry does not offer the two operations. The two routes' request
// records start at this entry: its fixture holds them (`routes` of
// `packages/contracts/fixtures/daemon-api/contracts/20261130015656_side-reviews.json`), and its
// test rows give each route's request type (`requests` of
// contract_20261130015656_side-reviews_test.go).
//
// sideReviewsContract is the id of this entry (contract_<id>_<slug>.go), the UTC second its author
// made it, which the build's order turns into the entry's number.
const sideReviewsContract = 20261130015656

func init() {
	registerEntry(contractEntry{
		id: sideReviewsContract, slug: "side-reviews",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{
			"POST /legion/v1/pull-request-reviewer",
			"POST /legion/v1/pull-request-verdict",
		}}},
	})
}
