package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/resolve",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightOpenOnly,
	Description: "Resolve ?ref=<KEY | owner/repo#n> to an issue key.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).resolveIssue(arg0, arg1)
	},
	Successor:    core.DeletedFor(http.MethodGet, "/issues?ref={ref}"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route resolves owner/repo#n by the external links that the issues held at the cut."},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: issuekit.IssueRefResolved{}, Params: issueResolveQuery{}},
	AbsentFields: []asof.AbsentField{},
})
