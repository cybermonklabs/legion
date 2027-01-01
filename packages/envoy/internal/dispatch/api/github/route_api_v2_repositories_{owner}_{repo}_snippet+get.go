package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightFiltered,
		OwnerRules:  gitHubSnippetOwnerRules(),
		Read:        gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "Both API versions send Cache-Control: private, no-store. " + gitHubSnippetAnswerText,
		Handler:     (&Server{Server: s}).getRepositorySnippet,
		Resource:    "snippet", Kind: routing.KindSingleton,
		Query:    gitHubSnippetQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
