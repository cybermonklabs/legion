package core

import (
	"maps"
	"net/http"
	"strings"
)

type GoingReadRows struct {
	kind, id, replies, item, issueQuery          string
	nothing, events, unheld, open, own, projects bool
	members                                      *goingReadMembers
}

type goingReadMembers struct {
	patterns []string
	rows     map[string]GoingReadRows
}

func (m *goingReadMembers) match(path string) string {
	named := strings.Split(path, "/")
	for _, pattern := range m.patterns {
		segments := strings.Split(pattern, "/")
		if len(segments) != len(named) {
			continue
		}
		matched := true
		for at, segment := range segments {
			matched = matched && (segment == named[at] || strings.HasPrefix(segment, "{") && named[at] != "")
		}
		if matched {
			return pattern
		}
	}
	return ""
}

var goingReadSourcesByHand = map[string]GoingReadRows{
	"/api/v2/me":              {nothing: true},
	"/api/v2/projects":        {open: true, projects: true},
	"/api/v2/ci-verification": {issueQuery: "issue"},
	"/api/v2/repositories/{owner}/{repo}/snippet": {own: true},
}

var goingPathItems = map[ProjectPath]string{
	ProjectPathNone:     "",
	ProjectPathIssue:    "",
	ProjectPathProject:  "",
	ProjectPathSession:  "",
	ProjectPathArtifact: sourceDocument,
	ProjectPathAsk:      sourceAsk,
	ProjectPathComment:  sourceComment,
	ProjectPathMessage:  sourceMessage,
}

const goingSessionKey = "session_id"

var goingListedRows = map[string]GoingReadRows{
	"artifacts": {kind: sourceDocument},
	"asks":      {kind: sourceAsk, replies: sourceComment},
	"comments":  {kind: sourceComment},
	"messages":  {kind: sourceMessage},
	"events":    {events: true},
}

func goingReadRowsOf(route ApiRoute) (GoingReadRows, bool) {
	if route.Sight == SightDeployment {
		return GoingReadRows{nothing: true}, true
	}
	item, typed := goingPathItems[route.ProjectOf]
	if !typed {
		return GoingReadRows{}, false
	}
	rows := goingListedRows[route.Resource]
	rows.item, rows.id = item, "id"
	if key := strings.TrimSuffix(strings.TrimPrefix(route.Key, "{"), "}"); key != "" && !strings.ContainsAny(key, "{}/") {
		rows.id = key
	}
	if rows.id == goingSessionKey {
		rows.kind = sourceSession
	}
	rows.unheld = route.Sight == SightUntilPrivate || route.Sight == SightOpenOnly && rows.kind == sourceSession
	rows.open = route.Sight == SightUntilPrivate || route.Sight == SightOpenOnly
	rows.own = route.Sight == SightOwn || strings.HasPrefix(route.Pattern, "/api/v2/me/") || strings.HasPrefix(route.Pattern, "/api/v2/settings/")
	switch {
	case route.ProjectOf != ProjectPathNone, rows.own, rows.open:
		return rows, true
	case route.Sight == SightFiltered:
		return rows, route.Kind == KindCollection || route.Kind == KindLog || route.Kind == KindReport
	}
	return GoingReadRows{}, false
}

// GoingReadSourcesOf says what an answer from each read the agent may make is made from. batches
// names, for each read that answers many single reads at once, the routes it may answer ("GET
// /api/v1/comments/{id}"), so that each member of its answer is made from what its single read
// is made from.
func GoingReadSourcesOf(routes []ApiRoute, agentReads func(pattern string) bool, batches map[string][]string) map[string]GoingReadRows {
	sources := make(map[string]GoingReadRows)
	for _, route := range routes {
		if route.Method != http.MethodGet || !agentReads(route.Pattern) {
			continue
		}
		if rows, decided := goingReadRowsOf(route); decided {
			sources[route.Pattern] = rows
		}
	}
	maps.Copy(sources, goingReadSourcesByHand)
	byName := make(map[string]ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	for pattern, names := range batches {
		rows, listed := sources[pattern]
		if !listed {
			continue
		}
		members := &goingReadMembers{rows: make(map[string]GoingReadRows)}
		for _, name := range names {
			route, held := byName[name]
			if !held {
				continue
			}
			members.patterns = append(members.patterns, route.Pattern)
			if member, decided := goingReadRowsOf(route); decided {
				members.rows[route.Pattern] = member
			}
		}
		rows.members = members
		sources[pattern] = rows
	}
	return sources
}
