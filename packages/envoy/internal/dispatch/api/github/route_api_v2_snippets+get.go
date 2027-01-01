package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/snippets", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightFilteredForAPI,
		OwnerRules: gitHubSnippetOwnerRules(),
		Read:       gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "repo names the repository, owner/name. " +
			"Every answer sends Cache-Control: private, no-store. " + gitHubSnippetAnswerText,
		Handler:  (&Server{Server: s}).getSnippets,
		Resource: "snippets", Kind: core.KindSingletonForAPI,
		Query:    snippetsQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
