package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/collaborators",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Everyone who worked an issue, running or not, as {issue_key, people, agents, legion_registry}. people (kind user) is one row per canonical login: the assignee, everyone who claimed it, posted a comment, message, ask or document version on it or its documents, or answered one of its asks. agents (kind session) is one row per session id: the same event actors that are sessions (the Legion daemon's legion-daemon:<PROJECT> writer left out), merged with every session that holds or held a role of the issue, which adds legion {role, role_token, started_at, replaced_by, replaced_at}." +
		" Those sessions are Dispatch's own records: each pair of a role and a session that the issue's stored role holders by" +
		" session (issue_role_session_holders, two sessions of one role among them) or one of its issue.role_holders_changed" +
		" events names, started_at being the first time Dispatch recorded the pair and role_token" +
		" the address that reaches the role, one token for every session of the role: the claim token stored for the" +
		" role's holder, of several the one the role-holders read names (an agent in a free place of the issue's pod, a task" +
		" agent and an agent with a plan's name claim their own names), and legion-<project>-<issue>-<role> lower-cased" +
		" where the stored set names no holder of the role, or no claim. The events carry the fold, one" +
		" session per role, so a session that has left the stored set is in the view only where a write made it its role's" +
		" fold holder. Within a role the sessions the stored set names are current and stand last, whatever the times, the" +
		" others before them, each group in the order of each pair's newest recorded time, then session id; replaced_by and" +
		" replaced_at name the session that comes after it and the first time that session took the role after this one's" +
		" last hold, null for a current session and for the role's last session. A session that held more" +
		" than one role is one row carrying the entry of the role the stored set names for it, or where the stored set names" +
		" none, the pair it took last (newest recorded time, ties in role order), standing where that entry stands." +
		" Each row carries reasons (assignee, claimed, posted, answered) and last_at; no running state. An agent" +
		" row also carries the newest title the session stamped on what it wrote. The route asks no listener, so legion_registry" +
		" is ok; a server of an earlier release answers unavailable when its listener did not answer, with only the sessions" +
		" the events name. An unknown issue returns 404 NOT_FOUND.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getIssueCollaborators(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/collaborators"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCollaborators{}},
})
