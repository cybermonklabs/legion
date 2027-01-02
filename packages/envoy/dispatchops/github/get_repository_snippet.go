package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RepositorySnippetInput is the input of GetRepositorySnippet. Blob is the ref and path of a GitHub
// file link.
type RepositorySnippetInput struct {
	routing.Chain
	Repository
	Blob string `query:"blob"`
	Lines
}

// GetRepositorySnippet reads the lines of a file link of the repository that its path names.
var GetRepositorySnippet = routing.Declare(Operations, routing.Operation[RepositorySnippetInput, SnippetOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/repositories/{owner}/{repo}/snippet",
		Description: snippetReadText + "Both API versions send Cache-Control: private, no-store. " + snippetAnswerText},
	Policy:  snippetPolicy("snippet", 0),
	Answers: snippetAnswers(),
})
