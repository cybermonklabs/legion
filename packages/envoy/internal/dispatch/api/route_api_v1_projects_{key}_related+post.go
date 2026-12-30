package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/related",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: fmt.Sprintf("The GET form of this route with its fields in a JSON body {title, text, exclude_issue, exclude_issues, keywords_only}, exclude_issues a list of issue keys: the related-item check over a title and a text as long as an issue's spec (the body's %[1]d MiB bound; a title over %[2]d characters is 400 CAP_EXCEEDED), writing no issue, ask, suggestion or related_checks record and waiting at most 5 seconds. The check weighs each word by how many of the project's items hold it: it reads the word counts the database keeps, or counts over the items where those do not cover the project yet, and changes neither. The two forms do not answer alike. This one is the check an agent runs to ask a question, so it answers other_projects beside related: at most 2 answered question asks of other projects, each with its state, a link to the ask and the project it stands in (owner.project), ranked by meaning alone and offered with no claim that they answer the question. The GET form answers none."+
		" The other_projects answers include only projects the caller may read. A private project the caller "+
		"may not read is 404 PROJECT_NOT_FOUND, as an unknown project is."+
		" POST reads {title, text, exclude_issue, exclude_issues, keywords_only} from a JSON body. The title "+
		"limit is %[3]s UTF-16 code units. text can use the remaining space in the %[1]d MiB JSON body. An "+
		"invalid project key returns 400 INVALID_PROJECT. An unknown project returns 404 PROJECT_NOT_FOUND. "+
		"The v2 successor is POST /api/v2/projects/{key}/related-searches. It takes the same fields in its "+
		"JSON body.",
		core.MaxJSONRequestBytes>>20, contracts.IssueTitleMax, core.RouteDescriptionNumbers.Sprintf("%d", contracts.IssueTitleMax),
	),
	OwnerRules: []store.OwnerRule{store.OwnerWeighsRelatedTerms},
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).postRelated(arg0, arg1)
	},
	GoingExempt:    core.GoingWriteNoToolYet,
	Successor:      core.SuccessorIs(http.MethodPost, "/projects/{key}/related-searches"),
	WriteClass:     core.ScopeProjectForAPI,
	DelegationRead: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.Suggestions{}, Request: core.RelatedRequest{},
	},
})
