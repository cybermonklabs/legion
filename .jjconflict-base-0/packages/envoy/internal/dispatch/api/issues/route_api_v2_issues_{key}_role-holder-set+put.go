package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Caller: routing.Caller{Kind: routing.CallerRoleHolderDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: fmt.Sprintf("Publish the session that holds each role of this issue, a "+
			"bearer naming its session in actor: role one of architect, planner, "+
			"implementer, tester, reviewer and merger or a role the issue's plan defines "+
			"(a name of the role grammar, "+
			"^[a-z][a-z0-9-]{0,31}$, other than controller) and session a session id of at most %d bytes, or [] for an "+
			"issue where no session holds a role. legion-daemon:<project> is the session the Legion daemon of the "+
			"issue's project writes as, <project> the key up to its first -. Only a Legion daemon publishes: the actor "+
			"must be session legion-daemon:<project>, or session legion-daemon:<P> of another project's daemon whose "+
			"broker token holds legion-status, names P and proves that session, and any other actor is 403 ROLE_HOLDER_FORBIDDEN, "+
			"or 403 ACTOR_SESSION_MISMATCH where the token proves another session; a "+
			"bearer caller names its own session, so a caller whose credential proves no session and acts for no "+
			"person, such as the shared token, can name the session of the issue's project's daemon, and so can the "+
			"daemon's own broker token, which holds legion-status and proves that session, and a credential "+
			"that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is "+
			"refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH where an agent token without the "+
			"scope person names a Legion daemon's session or another person's, and with 403 ROLE_HOLDER_FORBIDDEN "+
			"otherwise. A broker token that proves the session of the issue's project's daemon and holds no "+
			"legion-status is 403 ROLE_HOLDER_FORBIDDEN too. While the project's proven_sessions is on (PATCH "+
			"/api/v2/projects/{key}), the route takes a write only on a credential that proves that session, a broker "+
			"token of it, and any other is 403 ROLE_HOLDER_NOT_PROVEN, after the 400 refusals below. The body is the "+
			"issue's whole set and replaces the stored set under the issue's owner lock, so a session that it does "+
			"not name holds no role of the issue, two writes at once that name no expected_revision store the set "+
			"of the one that finishes last, and a pair that did not change keeps its recorded_at. expected_revision, "+
			"optional, is the revision of the fold the write replaces, as a read answered it: a whole number from 0, "+
			"or 400 INVALID_ROLE_HOLDER. Where the stored fold is at another revision the write is 409 "+
			"ROLE_HOLDERS_CHANGED and stores nothing, also where the body names the stored pairs, so of two writes "+
			"at once that name one revision and each change the pairs, one is stored and the other refused. A write that names none replaces "+
			"the set whatever its revision. A write that changes the fold appends one "+
			"issue event, issue.role_holders_changed, whose payload is the fold it "+
			"stored and the fold it replaced, each in the order the answer names them, as the "+
			"write's actor and at the write's time; GET /api/v2/issues/{key}/events serves it, so the log says which "+
			"session held each role at a past time, from the release that writes the event on. A write that keeps "+
			"the fold appends nothing. The event is quiet and notifies nobody, and the write takes a closed issue. "+
			"Answers 200 the fold of its stored by-session set, one session per role, %s, and %s. A body that "+
			"names expected_revision is always a write. Its unchanged-set "+
			"check compares the body, mapped to the by-session entries the write stores (no claim, works_step "+
			"false), with the whole stored by-session set it replaces, not the one-per-role set it answers; so a "+
			"body equal to GET /api/v2/issues/{key}/role-holder-set writes when the set by session holds a claim, "+
			"works_step true or a session the fold hides. It writes nothing only when the whole set and the "+
			"publisher proof match. A proved publication of the same set records the daemon's proof. "+
			"A body without holders, a "+
			"session that "+
			"is not a session id or is over %d bytes, a role or a session named twice and an empty session are each "+
			"400 INVALID_ROLE_HOLDER, and nothing is stored. The session of an ended claim keeps its role until the "+
			"daemon's next publication lands, and its process can still run in that window. 404 ISSUE_NOT_FOUND for "+
			"an issue that does not exist, once its rule admits the writer.", maxRoleHolderSessionBytes, issueRoleHoldersText, issueRoleHolderRevisionText, maxRoleHolderSessionBytes),
		Handler:  (&Server{Server: s}).putIssueRoleHoldersV2,
		Resource: "role-holder-set", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: issueRoleHoldersInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: issueRoleHolders{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.RoleHoldersInvalid, Code: apicode.InvalidRoleHolder},
			{Condition: apicode.RoleHolderSessionUnproven, Code: apicode.RoleHolderNotProven},
			{Condition: apicode.RoleHoldersRevised, Code: apicode.RoleHoldersChanged},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
