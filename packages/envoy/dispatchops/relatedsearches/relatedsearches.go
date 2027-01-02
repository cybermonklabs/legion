// Package relatedsearches declares the check for items like one that is not written yet. Package search
// of internal/dispatch/api holds its handler (RelatedOperations).
package relatedsearches

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("related-searches", routing.Policy{})

// OtherProjects is the include that asks for the items of other projects too.
const OtherProjects = "other_projects"

var Run = routing.Declare(Operations, routing.Operation[RunInput, RunAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/projects/{key}/related-searches",
		Description: "Run the related-item check an issue create runs over a title and a text as long as an issue's spec (checked " +
			"as the title, a newline and the text; either alone is enough), writing no issue, ask, suggestion or " +
			"related_checks record and waiting at most 5 seconds. The check weighs each word by how many of the project's " +
			"items hold it: it reads the word counts the database keeps, or counts over the items where those do not " +
			"cover the project yet, and changes neither. A title over 1000 characters is 400 CAP_EXCEEDED, and the text " +
			"is held to the body's 1 MiB bound. exclude_issue leaves that issue of the project and everything it holds " +
			"out of the results and out of the word statistics; exclude_issues leaves each of up to 50 issues of the " +
			"project out of the results alone (400 EXCLUDE_ISSUE_INPUT for a key the project does not hold, or a longer " +
			"list); keywords_only true skips meaning search. The related-item check finds comments and documents by their " +
			"words alone. Where it finds them by their words, it takes the comments and documents its keyword arms keep " +
			"in keyword order, each kind apart, and ranks each whose windows the reader may see, with every earlier one's " +
			"of its kind, fit within its kind's budget - 250 document windows, 50 comment windows - with the cosine of " +
			"its own nearest window the reader may see, and its hit names that window's block (block_id); the first of a " +
			"kind that does not fit, and every later one of the same kind, ranks on its words alone and names none, " +
			"whatever the offset and limit are, so a document that does not fit stops no comment's term. A window over a " +
			"block the reader may not see counts for nothing. Answers the create's advice.suggestions shape: outcome " +
			"found, none or not_made (a blank text is not_made, the reason in missing), search, search_note, search_query " +
			"and related, with up to 3 open issues before any item of another kind and everything a done issue owns last. " +
			"include=other_projects adds other_projects beside related where the check searched by meaning (never with " +
			"keywords_only true, nor where it fell back to keywords): at most 2 answered question asks of other projects " +
			"the caller may read, each with its state, a link to the ask and its project, ranked by meaning alone and " +
			"offered with no claim that they answer the question. 404 PROJECT_NOT_FOUND for a project that does not " +
			"exist, and for a private project the caller may not read, with one body for both.",
	},
	Policy: routing.Policy{
		Resource:       "related-searches",
		Kind:           routing.KindComputation,
		Caller:         routing.Caller{Kind: routing.CallerSignedIn},
		Sight:          routing.SightPath,
		OwnerRules:     []ownerrule.Rule{ownerrule.WeighsRelatedTerms},
		DelegationRead: true,
		Scope:          routing.ScopeProject,
		ProjectOf:      routing.ProjectPathProject,
		Versions:       routing.OnlyV2,
		Refusals: []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.ExcludeIssueInvalid, Code: apicode.ExcludeIssueInput},
		},
	},
})

type RunInput struct {
	routing.Chain
	Project string   `path:"key"`
	Include []string `query:"include" enum:"other_projects"`
	Body    RelatedCheckInput
}

type RunAnswer struct{ Body displaymodel.Suggestions }

type RelatedCheckInput struct {
	Title         string   `json:"title"`
	Text          string   `json:"text"`
	ExcludeIssue  string   `json:"exclude_issue"`
	ExcludeIssues []string `json:"exclude_issues"`
	KeywordsOnly  bool     `json:"keywords_only"`
}

// CheckText is what the check compares: the title, a newline and the text, or the one of them that is not blank.
func (input RelatedCheckInput) CheckText() string {
	title, text := strings.TrimSpace(input.Title), strings.TrimSpace(input.Text)
	if title == "" || text == "" {
		return title + text
	}
	return title + "\n" + text
}
