package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/collaborators", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/collaborators"),
		Description: "Everyone who worked an issue, running or not, one row each: a person is the " +
			"assignee or anyone who claimed it, posted a comment, message, ask or document version on it or its " +
			"documents, or answered one of its asks, newest first; an agent session " +
			"is such an event's actor that is a session (the Legion daemon's own writer left out), or a session that " +
			"holds or held a role of the issue, as the issue's role holders record it, which adds legion. " +
			"The people come first, then the sessions. Each row carries reasons (assignee, " +
			"claimed, posted, answered) and last_at; no running state. limit 1 to 200 (default 50) and offset; " +
			"legion_registry ok, since the route asks no listener (a server of an earlier release answers " +
			"unavailable when its listener did not answer, the rest still answered). " +
			"The envelope is {items, total, limit, offset, issue_key, legion_registry}, with people before sessions. " +
			"A person is one row per canonical login and an agent one row per session ID. " +
			"Legion history combines every stored role/session pair with pairs named by issue.role_holders_changed events. " +
			"The stored by-session set can name several current sessions for one role. Events hold only the fold, one session per role. " +
			"A departed session therefore appears from role history only if a publication made it the role's fold holder. " +
			"legion carries role, role_token, started_at, replaced_by and replaced_at. started_at is the first recorded time of that pair. " +
			"role_token is legion-<project>-<issue>-<role>, lowercased, shared by every session of the role. " +
			"Within a role, departed sessions precede current sessions regardless of time. Each group orders by its pair's newest recorded time, then session ID. " +
			"replaced_by identifies the next session in that order. replaced_at is its first recorded hold after the previous session's last hold. " +
			"Both are null for a current session and the role's last session. A session with several roles still has one row. " +
			"It uses its stored role, or the role it took last if none is current, with ties in role order. Its row stands in that entry's place. " +
			"Each agent carries the newest title stamped on what that session wrote, not a listener title. " +
			"The assignee, events and stored holder set are read in one repeatable-read snapshot, with titles read afterward. 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueCollaboratorsV2,
		Resource: "collaborators", Kind: kindCollection,
		Query:    issueCollaboratorsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueCollaboratorsV2{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
