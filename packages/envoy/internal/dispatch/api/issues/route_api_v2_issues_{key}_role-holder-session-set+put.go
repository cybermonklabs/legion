package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Caller: routing.Caller{Kind: routing.CallerRoleHolderDaemon}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/issues/{key}/role-holders"},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Description: fmt.Sprintf("Publish the session that holds each role of this issue by session, two "+
			"sessions of one role among them: role one of architect, planner, "+
			"implementer, tester, reviewer and merger or a role the issue's plan defines "+
			"(a name of the role grammar, ^[a-z][a-z0-9-]{0,31}$, other than controller), session a session id of at most %d bytes, claim the "+
			"Legion claim token of an agent of the issue it holds the role by (named at most once, left out for a "+
			"holder with none) and works_step whether that claim works the role's step, or [] for an issue where no "+
			"session holds a role. This is the whole set with each holder's claim; the one-session-per-role "+
			"/api/v2/issues/{key}/role-holder-set and /api/v1/issues/{key}/role-holders answer the fold of it, the "+
			"holder whose claim works the role's step, else the newest, with no claim. An authorized Legion daemon "+
			"must use a broker token with legion-status that proves its session. A daemon from another project "+
			"must use a token that also names its own project. "+
			"A token that proves another session than the actor names is 403 ACTOR_SESSION_MISMATCH, as is an agent token without the scope person that names a Legion daemon's session or another person's. "+
			"Among actors that the route's earlier checks admit, an actor other than the authorized daemon is 403 ROLE_HOLDER_FORBIDDEN, including the shared token when it names another project's daemon. The shared token, which proves no session, is 403 ROLE_HOLDER_NOT_PROVEN when it names the issue's own daemon, even on replay and regardless of proven_sessions. The "+
			"body is the issue's whole set by session and replaces the stored set under the issue's owner lock, so a "+
			"session that it does not name holds no role of the issue, two writes at once store the set of the one "+
			"that finishes last, and a pair that did not change keeps its recorded_at. A write that changes the fold "+
			"appends one issue event, issue.role_holders_changed, in the fold's one-session-per-role shape; a write "+
			"that keeps every fold pair appends nothing. The event is quiet and notifies nobody, and the write takes "+
			"a closed issue. Answers 200 the stored set by session, %s, each {role, session, claim, works_step, "+
			"recorded_at} ordered by role then session; a body naming the stored set already, in any order, "+
			"answers that set and writes nothing where the publisher proof also matches. Compared with a "+
			"shared-token publication, a proved publication of the same set records the daemon's proof. "+
			"A body without holders, a session that is not a session id or is "+
			"over %d bytes, a session or a claim named twice, a claim that is not of the issue, an empty session "+
			"and works_step with no claim are each 400 INVALID_ROLE_HOLDER, and nothing is stored. The session of an ended claim keeps "+
			"its role until the daemon's next publication lands, and its process can still run in that window. 403 "+
			"PROJECT_SCOPE for an issue that does not exist: the writer's broker token names its project, and the write resolves to none.", maxRoleHolderSessionBytes, issueRoleHoldersText, maxRoleHolderSessionBytes),
		Handler:                (&Server{Server: s}).putIssueRoleHolderSessionSet,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredRoleHolderSessions,
		Resource:               "role-holder-session-set", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: legionkit.IssueRoleHolderSetInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: legionkit.IssueRoleHolderSet{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.RoleHoldersInvalid, Code: apicode.InvalidRoleHolder},
			{Condition: apicode.RoleHolderSessionUnproven, Code: apicode.RoleHolderNotProven},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
