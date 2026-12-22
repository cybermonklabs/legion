package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/related",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: fmt.Sprintf("The GET form of this route with its fields in a JSON body {title, text, exclude_issue, exclude_issues, keywords_only}, exclude_issues a list of issue keys: the related-item check over a title and a text as long as an issue's spec (the body's %[1]d MiB bound; a title over %[2]d characters is 400 CAP_EXCEEDED), writing nothing and waiting at most 5 seconds. The two forms do not answer alike. This one is the check an agent runs to ask a question, so it answers other_projects beside related: at most 2 answered question asks of other projects, each with its state, a link to the ask and the project it stands in (owner.project), ranked by meaning alone and offered with no claim that they answer the question. The GET form answers none."+
		" The other_projects answers include only projects the caller may read. A private project the caller "+
		"may not read is 404 PROJECT_NOT_FOUND, as an unknown project is."+
		" POST reads {title, text, exclude_issue, exclude_issues, keywords_only} from a JSON body. The title "+
		"limit is %[3]s UTF-16 code units. text can use the remaining space in the %[1]d MiB JSON body. An "+
		"invalid project key returns 400 INVALID_PROJECT. An unknown project returns 404 PROJECT_NOT_FOUND. "+
		"The v2 successor is POST /api/v2/projects/{key}/related-searches. It takes the same fields in its "+
		"JSON body.",
		maxJSONRequestBytes>>20, contracts.IssueTitleMax, routeDescriptionNumbers.Sprintf("%d", contracts.IssueTitleMax),
	),
	Handler:   (*server).postRelated,
	Successor: successorIs(http.MethodPost, "/projects/{key}/related-searches"),
	// The POST form of the related-item check writes nothing. Its scope class is the project its
	// path names, which is the project it searches and the one a scoped credential may run it
	// over. Its answer also carries the answered questions of other projects (other_projects).
	// That leg holds them to the projects the caller may read (relatedOtherProjectsSQL), a read
	// rule, which no write check of this table decides.
	WriteClass:     scopeProject,
	DelegationRead: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: displaymodel.Suggestions{}, Request: relatedRequest{},
	},
})
