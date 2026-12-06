package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/collaborators",
	Auth:    authAny,
	Description: "Everyone who worked an issue, running or not, as {issue_key, people, agents, legion_registry}. people (kind user) is one row per canonical login: the assignee, everyone who claimed it, posted a comment, message, ask or document version on it or its documents, or answered one of its asks. agents (kind session) is one row per session id: the same event actors that are sessions (the Legion daemon's legion-daemon:<PROJECT> writer left out), merged with every session that holds or held a role of the issue, as the issue's role holders and their issue.role_holders_changed events record it, which adds legion {role, role_token, started_at, replaced_by, replaced_at}. Each row carries reasons (assignee, claimed, posted, answered) and last_at; no running state. The route asks no listener, so legion_registry is ok; a server of an earlier release answers unavailable when its listener did not answer, with only the sessions the events name." +
		" Those sessions are Dispatch's own records: each pair of a role and a session that the issue's stored role holders" +
		" (issue_role_holders) or one of its issue.role_holders_changed events names, started_at being the first time Dispatch" +
		" recorded the pair and role_token legion-<project>-<issue>-<role> lower-cased. Within a role the session the stored set" +
		" names is the current one and stands last, whatever the times, the others before it in the order of each pair's newest" +
		" recorded time, then session id; replaced_by and replaced_at name the session that comes after it and the first time" +
		" that session took the role after this one's last hold, null for the role's last session. A session that held more" +
		" than one role is one row carrying the entry of the role the stored set names for it, or where the stored set names" +
		" none, the pair it took last (newest recorded time, ties in role order), standing where that entry stands. An agent" +
		" row also carries the newest title the session stamped on what it wrote. An unknown issue returns 404 NOT_FOUND.",
	Handler:   (*server).getIssueCollaborators,
	Successor: successorIs(http.MethodGet, "/issues/{key}/collaborators"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: issueCollaborators{}},
})
