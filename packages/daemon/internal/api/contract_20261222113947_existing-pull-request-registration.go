package api

// 20261222113947 existing-pull-request-registration: register_plan takes a task that names an
// existing pull request of the issue's repository as its work. It refuses a plan that names the
// same pull request for more than one task or names a pull request already held by another task
// of the daemon's project. It answers 409 PLAN_REFUSED and identifies the existing task, by
// issue and task ID for a binding on another issue. It does not write the refused plan.
// No request or response shape changes.
const existingPullRequestRegistrationContract = 20261222113947

func init() {
	registerEntry(contractEntry{id: existingPullRequestRegistrationContract, slug: "existing-pull-request-registration"})
}
