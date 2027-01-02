package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues", Caller: routing.Caller{Kind: routing.CallerIssueCreator}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: fmt.Sprintf("Create an issue, a bearer naming its session in actor: a "+
			"native issue in project, or one imported from a GitHub owner/repo#n named in external into project. Every "+
			"create names its project, an import included: external with no project, or an empty one, is 400 "+
			"INVALID_ISSUE, and an external ref already linked to an issue of another project is 400 "+
			"EXTERNAL_PROJECT_MISMATCH. A credential that names one project creates in another project as a "+
			"credential that names none may, but a project that does not exist and a private project the "+
			"credential does not name are alike 404 NOT_FOUND, with nothing created; with DISPATCH_ISSUE_CREATE_SCOPE "+
			"on, such a credential that holds issue-create and not person creates only in its own project. assignee defaults to the creating person, the personal token's owner, "+
			"the parent's assignee when the parent is of the issue's own project, or the project's default "+
			"assignee. unassigned true creates the issue with a null assignee; it cannot be combined with a non-null assignee. "+
			"With DISPATCH_ISSUE_CREATE_SCOPE on, issue creation needs person or issue-create on the authenticated "+
			"credential, and issue-create without person on a credential that names one project creates only in that "+
			"project. Holding neither scope, or issue-create without person on a credential that names another project, "+
			"is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, before any issue, parent link, graph node or event "+
			"is written. The setting is off by default. This applies to external imports too and changes no other "+
			"access, P0 or parent rule. "+
			"due_date sets an optional calendar day (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null; a day "+
			"in the past is taken; any other value is 400 DUE_DATE_INPUT). A title over %d "+
			"characters is 400 CAP_EXCEEDED. An unforced create, not an import, that is a near copy of an issue "+
			"of the same project that is not done and is not its ancestor is 409 POSSIBLE_DUPLICATE with the "+
			"candidates; a near-copy read that does not answer in time lets the create in. Answers 201 the issue with advice beside it, and 200 the issue an "+
			"external ref already imported. After the write commits, a related-item check searches the project by "+
			"meaning and by its rarest words and waits at most 5 seconds; the advice's suggestions say whether it found "+
			"related items (outcome found, none or not_made with the reason in missing), how it searched, the three items "+
			"most like the new issue with each ask item's answer state, words to search with by hand (search_query), and "+
			"under force the near copies forced past (title_matches). A dependency in needs or blocked_by that would make the new issue wait on "+
			"itself through its parent, or whose check would read the issues under more than 1,024 top issues, is 409 ISSUE_CYCLE. "+DependencyConflictText+"A priority of 0 needs the p0 scope or the project's "+
			"registered controller on its own broker credential; Dispatch binds a controller for P0 only when its "+
			"project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it. "+
			"A create that names priority 0 without either authority is 403 OAUTH_SCOPE_REQUIRED naming p0, under "+
			"a WWW-Authenticate challenge for p0, and writes nothing. A person at a browser holds p0, a personal token "+
			"holds it only where its maker gave it, a Dispatch sign-in's token only where its person ticked it, and a "+
			"create that names a priority of 1 to 3 needs no scope; a priority that an issue above the new issue has "+
			"is none of its own. A new issue with no priority of its own takes its parent's resolved_priority: the "+
			"parent's own priority if set, or the nearest priority above it in any project otherwise. A new issue with no priority "+
			"under a P0 parent needs the p0 scope unless the parent's own architect qualifies or the controller "+
			"registered for the new issue's project uses its own broker credential. The controller's credential "+
			"must prove the registered session. The parent's architect must be a session in one of the parent's own "+
			"architect rows of issue_role_session_holders (PUT /api/v2/issues/{key}/role-holder-session-set), in whatever project the "+
			"parent is. If that project requires proven sessions, the architect's credential must prove that "+
			"session and the daemon must have published the holder with its own proved session. "+
			"An architect further above, a holder of another role of the parent and the parent's claim "+
			"holder do not qualify as the parent's architect. Without the p0 scope or either exception, Dispatch "+
			"returns 403 OAUTH_SCOPE_REQUIRED with a WWW-Authenticate challenge for p0 before the near-copy check "+
			"and writes nothing. A parent that does not exist, or one of a private project that the credential "+
			"does not name, gets the normal parent refusal. A create with no priority needs no p0 scope if it has no "+
			"parent or its parent does not resolve to P0. A create from a ref that Dispatch already imported "+
			"answers that issue and sets no priority. needs and blocked_by name the issue keys it waits on; "+
			"a null under either name is taken as absent. A non-null needs takes precedence unless both names "+
			"carry identical JSON bytes, which are read and refused as blocked_by. Equal decoded lists with "+
			"different whitespace or escape bytes select needs. Invalid selected needs is 400 NEEDS_INPUT. "+
			"A new child of a parent in its own project takes the rank immediately after whichever of the parent and "+
			"its open descendants in that project stands last on the board. Where no rank fits right after that issue, "+
			"the child takes its rank and stands after it by creation time, and where an issue of its project and of "+
			"that rank was made after the create began, the server runs the create again from its start; after three tries that each met "+
			"such an issue, the create is 409 RANK_CONTENDED, changes nothing, and can be retried.", contracts.IssueTitleMax),
		Handler:                (&Server{Server: s}).createIssueV2,
		OwnerRules:             []store.OwnerRule{store.OwnerWeighsRelatedTerms},
		AuthorizeStoredSuccess: s.AuthorizeStoredIssue,
		Resource:               "issues", Kind: routing.KindCollection, Key: "{key}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: issuekit.CreateIssueInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: model.Issue{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}},
			Also: []routing.StatusBody{{
				Status: http.StatusOK, Body: model.Issue{},
				Advice: displaymodel.WriteAdvice{}, OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}},
			}},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: issuekit.IssueDuplicateError{}},
				{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
			},
		},
		Scope: routing.ScopeProjectInBody,
		Refusals: issueFieldRefusals(core.MarkdownWriteRefusals(
			dependencyLoopRefusal, dependencyTreesRefusal, GraphMovedRefusal, IssueRefInvalidRefusal,
			ParentStatusConflictRefusal, core.DocumentServiceDownRefusal, core.PointerIndexOwedRefusal,
			apicode.Refusal{Condition: apicode.IssueCreateWithoutScope, Code: apicode.IssueCreateScopeRequired},
			apicode.Refusal{Condition: apicode.IssueRefAmbiguous, Code: apicode.AmbiguousIssueRef},
			apicode.Refusal{Condition: apicode.ExternalOfAnotherProject, Code: apicode.ExternalProjectMismatch},
			apicode.Refusal{Condition: apicode.TitleNearCopy, Code: apicode.PossibleDuplicate},
			apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
		)...),
	}
})
