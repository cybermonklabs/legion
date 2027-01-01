package github

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/snippets", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, FullMembersOnly: true,
		OwnerRules: gitHubSnippetOwnerRules(),
		Read:       gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "repo names the repository, owner/name. " +
			"Every answer sends Cache-Control: private, no-store. " + gitHubSnippetAnswerText,
		Handler:  (&Server{Server: s}).getSnippets,
		Resource: "snippets", Kind: routing.KindSingleton,
		Query:    snippetsQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
