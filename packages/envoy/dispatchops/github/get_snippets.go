package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SnippetsQuery names the lines to read as RepositorySnippetQuery does, and their repository.
type SnippetsQuery struct {
	Repo string `query:"repo" required:"true"`
	Blob string `query:"blob" required:"true"`
	From int    `query:"from" min:"1" max:"2147483647"`
	To   *int   `query:"to" min:"1" max:"2147483647"`
}

// SnippetsInput is the input of GetSnippets.
type SnippetsInput = routing.In[SnippetsQuery, nothing]

// GetSnippets reads the lines of a file link of the repository that its query names.
var GetSnippets = routing.Declare(Operations, routing.Operation[SnippetsInput, SnippetOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/snippets",
		Description: snippetReadText + "repo names the repository, owner/name. " +
			"Every answer sends Cache-Control: private, no-store. " + snippetAnswerText},
	Policy:  snippetPolicy("snippets", routing.OnlyV2),
	Query:   SnippetsQuery{},
	Answers: snippetAnswers(),
})
