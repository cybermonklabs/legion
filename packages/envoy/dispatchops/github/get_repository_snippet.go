package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RepositorySnippetQuery names the lines to read: the ref and path of a GitHub file link, and its
// lines.
type RepositorySnippetQuery struct {
	Blob string `query:"blob"`
	From int    `query:"from" min:"1" max:"2147483647"`
	To   *int   `query:"to" min:"1" max:"2147483647"`
}

// RepositorySnippetInput is the input of GetRepositorySnippet.
type RepositorySnippetInput = routing.In[RepositorySnippetQuery, nothing]

// GetRepositorySnippet reads the lines of a file link of the repository that its path names.
var GetRepositorySnippet = routing.Declare(Operations, routing.Operation[RepositorySnippetInput, SnippetOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/repositories/{owner}/{repo}/snippet",
		Description: snippetReadText + "Both API versions send Cache-Control: private, no-store. " + snippetAnswerText},
	Policy:  snippetPolicy("snippet", 0),
	Query:   RepositorySnippetQuery{},
	Answers: snippetAnswers(),
})
