package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1Issues = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues",
	Caller:  routing.Caller{Kind: routing.CallerIssueCreator},
	Sight:   routing.SightOpenOnly,
	Description: fmt.Sprintf("Create an issue (native, or from a GitHub owner/repo#n ref); assignee defaults to the creating person, the personal token's owner, the parent's assignee when the parent is of the issue's own project, or the project's default assignee. due_date sets an optional calendar day (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null; a day in the past is taken; any other value is 400 DUE_DATE_INPUT). Every create names its project, a create from a ref included: external with no project, or an empty one, is 400 INVALID_ISSUE. A title over %d characters is 400 CAP_EXCEEDED. "+
		"unassigned true leaves the assignee null. Combining it with a signed-in person's assignee is "+
		"400 INVALID_ISSUE and creates nothing. A null assignee is allowed; an unknown person is "+
		"400 ASSIGNEE_NOT_ALLOWED. Omitting unassigned or setting it to false preserves the default-assignee rule. "+
		"With DISPATCH_ISSUE_CREATE_SCOPE on, issue creation needs person or issue-create on the authenticated credential, and issue-create without person on a credential that names one project creates only in that project. Holding neither scope, or issue-create without person on a credential that names another project, is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, before any issue, parent link, graph node or event is written. The setting is off by default. This applies to external imports too and changes no other access, P0 or parent rule. "+
		"A priority of 0 needs the p0 scope or the project's registered controller on its own broker credential; Dispatch binds a controller for P0 only when its project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it. A create that names priority 0 without either authority is 403 OAUTH_SCOPE_REQUIRED naming p0, under a WWW-Authenticate challenge for p0, and writes nothing. A person at a browser holds p0, a personal token holds it only where its maker gave it, a Dispatch sign-in's token only where its person ticked it, and a create that names a priority of 1 to 3 needs no scope; a priority that an issue above the new issue has is none of its own. "+
		"A new issue with no priority of its own takes its parent's resolved_priority: the parent's own priority if set, or the nearest priority above it in any project otherwise. "+
		"A new child of a parent in its own project takes the rank immediately after whichever of the parent and its open descendants in that project stands last on the board. "+
		"Open means any status except done. The walk continues through done descendants, so an open issue under one can still determine placement. "+
		"With no open descendant the child goes immediately after the parent. Creation leaves existing ranks and manual board moves unchanged (boardrank.NewIssueRank): where no rank fits right after that issue, the child takes its rank and stands after it by creation time, and where an issue of its project and of that rank was made after the create began, the server runs the create again from its start; after three tries that each met such an issue, the create is 409 RANK_CONTENDED, changes nothing, and can be retried. "+
		"With no parent, or a parent in another project, the issue goes after its project's last issue. "+
		"A new issue with no priority under a P0 parent needs the p0 scope unless the parent's own architect qualifies or the controller registered for the new issue's project uses its own broker credential. "+
		"The controller's credential must prove the registered session. The parent's architect must be a session in one of the parent's own architect rows of issue_role_session_holders (PUT /api/v2/issues/{key}/role-holder-session-set), in whatever project the parent is. If that project requires proven sessions, the architect's credential must prove that session and the daemon must have published the holder with its own proved session. "+
		"An architect further above, a holder of another role of the parent and the parent's claim holder do not qualify as the parent's architect. "+
		"Without the p0 scope or either exception, Dispatch returns 403 OAUTH_SCOPE_REQUIRED with a WWW-Authenticate challenge for p0 before the near-copy check and writes nothing. A parent that does not exist, or one of a private project that the credential does not name, gets the normal parent refusal. "+
		"A create with no priority needs no p0 scope if it has no parent or its parent does not resolve to P0. A create from a ref that Dispatch already imported answers that issue and sets no priority. "+
		"advances is the priorities the new issue advances, a list of priority ids: more than %d of them, counted before duplicates are removed, an id no priority carries, and one whose priority is gone are each 400 ADVANCES_INPUT, and the create writes nothing; a create carries no advances_revision and is never refused for one, since the new issue holds no relation yet. A parent that is closed, where it or an issue above it is a closed issue of a project that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, is 409 PARENT_STATUS_CONFLICT {code, error, issues: [{key, title, status, relation}]}, issues naming that parent with relation parent; reopen it first, or file the issue under an open parent or none. After the write commits, a related-item check searches the project by meaning and by its rarest words and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome found, none or not_made with the reason in missing), how it searched (search, search_note), the three items most like the new issue, one per owner, with each ask item's answer state, words to search with by hand (search_query), and under force the near copies forced past (title_matches), or the likely duplicate an unforced create was told (likely_duplicate)."+
		" Create an issue and its primary document. If spec is missing or blank, version 1 of the primary "+
		"document is empty. repo sets the issue’s own repository, independent of the project’s default. A "+
		"repo value that is not owner/name returns 400 INVALID_ISSUE. POST /api/v2/issues uses the same "+
		"due_date rules. An invalid due_date returns 400 DUE_DATE_INPUT without creating an issue. parent can "+
		"name an issue in another project. A missing parent returns 400 PARENT_INPUT. A chain more than %d "+
		"links deep returns 409 PARENT_INPUT. The check counts links across projects. A project-scoped "+
		"credential gets the same 400 PARENT_INPUT for a parent in a private project it does not name as for "+
		"a missing parent. A parent in another project does not pass down its repository, components, "+
		"architecture owner, legion label or assignee. Those inheritance rules stop at the project boundary. "+
		"In the absence of an explicit or inherited repository, resolved_repo uses the issue’s project "+
		"default. Without an explicit assignee or a caller acting for a person, a cross-project child uses "+
		"its own project’s default assignee. Dispatch measures the trimmed title in UTF-16 units before the "+
		"duplicate check. A possible duplicate of an open issue in the project returns 409 POSSIBLE_DUPLICATE "+
		"with candidates. The check excludes ancestors and does not refuse a forced create. Dispatch returns "+
		"the refusal only after it confirms the near_copy_checks row. If it cannot confirm the row, the check "+
		"does not refuse the create and advice.suggestions.near_copy_check reports the candidate. A GitHub "+
		"import skips the duplicate check. A missing project on an import returns project is required when "+
		"external is set and writes nothing. A forced create records the candidates it bypassed in "+
		"forced.past on issue.created. An ask block must contain one or more paragraphs, optionally followed "+
		"by one bullet list. An invalid ask block returns 400 INVALID_ASK_BLOCK. Markdown above %[4]s "+
		"weighted elements returns 413 CAP_EXCEEDED with the line where it exceeds the limit. The stored "+
		"Markdown must fit within %[5]d MiB and %[4]s weighted elements. If it does not, the route returns 413 "+
		"CAP_EXCEEDED. A check block that does not satisfy its ci_check or ci_repo rules returns 400 INVALID_CI_CHECK. "+
		"With the parent status rule on, creation under a parent and closing that parent both lock the parent "+
		"row. The operation that reaches the row second is refused. No server setting selects the project for "+
		"an import.",
		contracts.IssueTitleMax, contracts.MaxIssueAdvances, core.ParentDepthCap,
		core.RouteDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements), pmdoc.MaxDocumentBytes>>20,
	) + " " + core.PointerIndexOwedDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).createIssue(arg0, arg1)
	},
	OwnerRules:             []store.OwnerRule{store.OwnerWeighsRelatedTerms},
	AuthorizeStoredSuccess: (*core.Server).AuthorizeStoredIssue,
	Successor:              core.SuccessorIs(http.MethodPost, "/issues"),
	WriteClass:             routing.ScopeProjectInBody,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.Issue{}, Request: issuekit.CreateIssueInput{}, Advice: displaymodel.WriteAdvice{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: model.Issue{}}},
		Refusals: []routing.StatusBody{
			{Status: http.StatusConflict, Body: issuekit.IssueDuplicateError{}},
			{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
		},
	},
})
