package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:       core.SightFilteredForAPI,
		OwnerRules:  gitHubSnippetOwnerRules(),
		Read:        gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "Both API versions send Cache-Control: private, no-store. " + gitHubSnippetAnswerText,
		Handler:     (&Server{Server: s}).getRepositorySnippet,
		Resource:    "snippet", Kind: core.KindSingletonForAPI,
		Query:    gitHubSnippetQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
