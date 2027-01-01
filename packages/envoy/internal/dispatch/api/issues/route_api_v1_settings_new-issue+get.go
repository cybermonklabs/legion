package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/new-issue",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightFiltered,
	OwnerRules:  []ownerrule.Rule{store.OwnerReadsNewIssueSettings},
	Description: "What the dashboard's search bar files a person's unmatched typed words as: {label, session}. PUT /api/v2/settings/new-issue sets both for the deployment. Until a pair is stored, DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty, and so is the session for a caller who may not see it. Each upgraded process reads the stored pair, which survives a restart. An older server reads only its environment; wait until all processes are upgraded before writing the pair. Rolling back to an older server reads its environment but leaves the stored pair for a later upgrade. The bar writes the issue itself through the issue routes.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).GetNewIssueSettings(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/settings/new-issue"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: core.NewIssueSettings{}},
})
