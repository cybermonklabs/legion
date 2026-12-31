package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/credential-requests", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/credential-requests"),
		Description: "The credential requests waiting on the caller, from the secrets broker: those still pending, newest " +
			"first, then the expired ones nobody has dismissed, newest first. They are those naming the caller or a " +
			"group whose last good read lists the caller and is at most two hours old, a shared secret's request that " +
			"names the caller as the person responsible " +
			"for the agent that made it, names no such person, or names one who may not see it, and a service's " +
			"machine login, which anyone signed in decides (one an older broker opened naming a person is listed for " +
			"that person alone). A secret request of a private project the caller may not see is " +
			"left out, and one the broker cannot ask Dispatch about is left out while it cannot: a request for a " +
			"secret tagged with a project whatever the broker kept, and any other unless the broker kept an answer " +
			"from within the hour that showed the caller each project the request's session names or whose issue " +
			"its reason names. A secret request's approve_url is " +
			"the broker's own page where it is decided. The caller is the approver; no query names another. A " +
			"caller Dispatch calls a restricted member is no approver of a secret or of a service's machine login, " +
			"so their list holds their own machine logins alone; while the broker cannot ask Dispatch what kind of " +
			"member the caller is, it holds none of those other rows either, unless the broker kept the caller as a " +
			"full member within the hour. Needs the person scope. " +
			"limit 1 to 200 (default 50) and after: a page that has a next one names it in next_after, which after takes, and " +
			"in a Link header with rel=\"next\". A page can hold fewer requests than its limit, or none, and still have a next " +
			"one. total is null, since the broker reads the page alone: GET /api/v2/credential-requests/waiting-count counts the " +
			"pending ones. " + core.BrokerRelayText + ", so a client tells a Dispatch with no broker from one with " +
			"nothing waiting.",
		Handler:  (&Server{Server: s}).listCredentialRequestsV2,
		Resource: "credential-requests", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       credentialRequestsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: credentialRequestsV2{}, Refusals: core.BrokerRefusalAnswers(brokerPendingCall)},
		Refusals:    core.ListRefusals(core.BrokerRefusals(nil, brokerPendingCall)...),
		RefusalForm: core.RefusalProblem,
	}
})
