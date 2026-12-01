package api

// 20261129225241 acceptance-role: a plan step `acceptance` with no key asks Legion for a fresh
// agent of the role `acceptance`, which reads the work at its place in the task and ends the step
// by its own verdict, and a task with no pull request ends at its retro. So the served state can
// name a claim of the role `acceptance`: a stranded claim's, a waiting wake's and a pause stop's
// `role`, and an issue's `placeRole`, and a registration names it. The role is
// one outside Legion's six, which the deployment roles' entry's band already leaves out of the
// state served a caller below that entry (withoutDeploymentRoleClaims), and which a caller at or
// above it reads by the role grammar, so this entry adds no band. Its completion on
// `POST /legion/v1/handoff/complete` names `verdict` `pass` or `fail` and `commit` (`400
// STEP_VERDICT_REQUIRED`, `400 MISSING_FIELD`), and so does a reviewer's of an issue with no pull
// request record, which no review on GitHub decides; a tester's and a planner's report with no
// `commit`, in a task whose plan holds no step of the type implementation, answers `400
// MISSING_FIELD`. `POST /legion/v1/signoff` refuses a sign-off of an acceptance whose agent is not
// the owner `409 SIGNOFF_NOT_THE_OWNERS`. Where no step before an owner's review step, or the fresh
// agent's, holds a commit for it to read, its `sign_off` and `request_backward_move` name the
// commit it read in `commit` (the review-commit entry's field), and one with none answers `409
// OWNER_COMMIT_REQUIRED` and records nothing from a caller whose claim recorded a plugin contract at
// or above the review-commit entry (commitRequired); a worker's `request_backward_move` of a review
// step that ends by its verdict names it so too. The `INVALID_ROLE` refusal names `acceptance`
// among the roles a claim can be on, and the `VERDICT_ROLE_FORBIDDEN` refusal names the role
// acceptance and a reviewer of an issue with no pull request among those that report a verdict.
// No route, no request field and no key of an answer moves. Why: a plan can ask for the acceptance
// of its work by an agent that did none of it, and can hold a task that opens no pull request;
// with no pull request no review on GitHub can decide a review step, so the step's agent ends it
// by its verdict, and in a task with no step of the type implementation every step reports the
// commit it stands on or read, so the step after it has a commit to read.
//
// acceptanceRoleContract is this entry's id, never a contract number: each build numbers the entry
// by its place in main's merge order (entryNumber).
const acceptanceRoleContract = 20261129225241

func init() {
	registerEntry(contractEntry{id: acceptanceRoleContract, slug: "acceptance-role"})
}
