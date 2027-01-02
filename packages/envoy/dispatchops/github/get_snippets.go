package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SnippetsInput is the input of GetSnippets. Repo is owner/name, and Blob the ref and path of a GitHub
// file link.
type SnippetsInput struct {
	routing.Chain
	Repo string `query:"repo" required:"true"`
	Blob string `query:"blob" required:"true"`
	Lines
}

// GetSnippets reads the lines of a file link of the repository that its query names.
var GetSnippets = routing.Declare(Operations, routing.Operation[SnippetsInput, SnippetOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/snippets",
		Description: snippetReadText + "repo names the repository, owner/name. " +
			"Every answer sends Cache-Control: private, no-store. " + snippetAnswerText},
	Policy:  snippetPolicy("snippets", routing.OnlyV2),
	Answers: snippetAnswers(),
})
