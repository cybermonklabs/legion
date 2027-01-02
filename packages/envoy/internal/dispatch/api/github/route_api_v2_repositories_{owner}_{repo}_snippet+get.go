package github

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightFiltered,
		OwnerRules:  gitHubSnippetOwnerRules(),
		Read:        gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "Every answer sends Cache-Control: private, no-store. " + gitHubSnippetAnswerText,
		Handler:     (&Server{Server: s}).getRepositorySnippet,
		Resource:    "snippet", Kind: routing.KindSingleton,
		Query:    gitHubSnippetQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
