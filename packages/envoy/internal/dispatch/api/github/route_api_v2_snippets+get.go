package github

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/snippets", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightFilteredForAPI,
		OwnerRules: gitHubSnippetOwnerRules(),
		Read:       gitHubSnippetReadClass,
		Description: gitHubSnippetReadText + "repo names the repository, owner/name. " +
			"An answer that names its caller in Dispatch-Caller sends Cache-Control: private, no-store. " +
			"One that names none, such as the 401 without a sign-in, sends no Cache-Control. " + gitHubSnippetAnswerText,
		Handler:  (&Server{Server: s}).getSnippets,
		Resource: "snippets", Kind: core.KindSingletonForAPI,
		Query:    snippetsQuery{},
		Shape:    gitHubSnippetShape(),
		Refusals: gitHubSnippetRefusals(),
	}
})
