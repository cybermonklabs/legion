package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/collaborators",
	Auth:        authAny,
	Description: "Everyone who worked an issue, running or not, as {issue_key, people, agents, legion_registry}. people (kind user) is one row per canonical login: the assignee, everyone who claimed it, posted a comment, message, ask or document version on it or its documents, or answered one of its asks. agents (kind session) is one row per session id: the same event actors that are sessions (the Legion daemon's legion-daemon:<PROJECT> writer left out), merged with every session that holds or held a role of the issue, as the issue's role holders and their issue.role_holders_changed events record it, which adds legion {role, role_token, started_at, replaced_by, replaced_at}. Each row carries reasons (assignee, claimed, posted, answered) and last_at; no running state. The route asks no listener, so legion_registry is ok; a server of an earlier release answers unavailable when its listener did not answer, with only the sessions the events name.",
	Handler:     (*server).getIssueCollaborators,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/collaborators"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: issueCollaborators{}},
})
