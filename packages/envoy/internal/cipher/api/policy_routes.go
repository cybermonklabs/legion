package api

import "net/http"

// policyRoutes is every policy-sensitive route, by its method and pattern: each one whose answer a
// policy decision, a grant's reuse, a grant's end or a release can change, and each one that
// refuses where the process cannot use the committed policy: the enrollments,
// their renewals and the token logins the policy decides, every route a launcher or a service
// proves itself to, since which service an account is belongs to the policy too, and the token
// exchange. Each answer of one
// writes the line answer.PolicyCompletedMessage names (handle), so a count of those lines misses no
// refusal.
// TestEveryRouteIsClassifiedForThePolicyLine names every other route with why it is none, so a new
// row of routes is put on one side or the other.
//
// GET /healthz is none although it can answer 503 POLICY_STALE: a probe is no request of the policy,
// and its refusal only moves traffic to another pod.
var policyRoutes = []string{
	http.MethodPost + " /v1/enrollments",
	http.MethodDelete + " /v1/enrollments/{id}",
	http.MethodGet + " /v1/enrollments/self",
	http.MethodPost + " /v1/enrollments/{id}/renew",
	http.MethodPost + " /v1/enrollments/carried",
	http.MethodPost + " /v1/launcher-credentials/token",
	http.MethodPost + " /v1/oauth/token",
	http.MethodPost + " /v1/oauth/exchange/pod-sessions",
	http.MethodPost + " /v1/oauth/exchange/pod-sessions/release",
	http.MethodPost + " /v1/oauth/exchange/pane-sessions",
	http.MethodPost + " " + ordinaryInstallRoute,
	http.MethodGet + " " + ordinaryInstallRoute,
	http.MethodPost + " " + ordinaryInstallRoute + "/retire-request",
	http.MethodPost + " " + ordinaryInstallRoute + "/{admission}/retire",
	http.MethodGet + " " + ordinaryObservationRoute + "/runs",
	http.MethodPost + " " + ordinaryObservationRoute + "/import",
	http.MethodGet + " " + ordinaryObservationRoute + "/github/{path...}",
	http.MethodPost + " /v1/requests",
	http.MethodGet + " /v1/requests/{id}",
	http.MethodPost + " /v1/requests/{id}/cancel",
	http.MethodPost + " /v1/grants/{id}/values",
	http.MethodPost + " /v1/grants/{id}/revoke",
	http.MethodGet + " /v1/pending",
	http.MethodGet + " /v1/pending/count",
	http.MethodPost + " /v1/credential-requests/{record}/approve",
	http.MethodPost + " /v1/credential-requests/{record}/deny",
	http.MethodPost + " /v1/credential-requests/{record}/dismiss",
	http.MethodGet + " /v1/grants",
	http.MethodPost + " /v1/grants/{id}/revoke-by-approver",
	http.MethodPost + " /v1/github/app-operations",
	http.MethodGet + " /v1/operator/grants",
	http.MethodGet + " /v1/operator/machines",
	http.MethodPost + " /v1/operator/machines/{id}/revoke",
	http.MethodPost + " /v1/operator/machines/{id}/retire",
	http.MethodPost + " /v1/operator/grants/{id}/revoke",
	http.MethodPut + " /v1/operator/containers/{name}",
	http.MethodPost + " /v1/secrets/{name}/reread",
	http.MethodGet + " /approve/{record}",
	http.MethodPost + " /approve",
}
