package github

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/snippets"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightFiltered,
		OwnerRules:  snippets.OwnerRules,
		Read:        snippets.ReadClass,
		Description: snippets.ReadText + "Both API versions send Cache-Control: private, no-store. " + snippets.AnswerText,
		Handler:     (&Server{Server: s}).getRepositorySnippet,
		Resource:    "snippet", Kind: routing.KindSingleton,
		Query: gitHubSnippetQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: snippets.GitHubSnippetAnswer{}, NoETag: snippets.NoETag, Headers: snippets.Headers,
		},
		Refusals: append([]apicode.Refusal{core.UndeclaredKeyRefusal}, snippets.Refusals...),
	}
})
