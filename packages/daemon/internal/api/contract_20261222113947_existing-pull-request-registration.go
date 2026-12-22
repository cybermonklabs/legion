package api

// 20261222113947 existing-pull-request-registration: register_plan takes a task that names an
// existing pull request in the issue's repository or its configured rename partner. It refuses
// a pull request in another repository, the same pull request named for more than one task, or
// a pull request held by another task in the project. It answers 409 PLAN_REFUSED, identifies
// the issue and task that hold the pull request where applicable, and does not write the plan.
// No request or response shape changes.
const existingPullRequestRegistrationContract = 20261222113947

func init() {
	registerEntry(contractEntry{id: existingPullRequestRegistrationContract, slug: "existing-pull-request-registration"})
}
