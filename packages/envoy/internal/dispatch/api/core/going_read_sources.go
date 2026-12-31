package core

import (
	"maps"
	"net/http"
	"strings"
)

type GoingReadRows struct {
	kind, id, replies, item, issueQuery          string
	nothing, events, unheld, open, own, projects bool
}

var goingReadSourcesByHand = map[string]GoingReadRows{
	"/api/v1/whoami":          {nothing: true},
	"/api/v2/me":              {nothing: true},
	"/api/v2/projects":        {nothing: true, unheld: true, open: true, projects: true},
	"/api/v1/agents":          {kind: sourceSession, id: "session_id", unheld: true, open: true},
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

var goingListedRows = map[string]GoingReadRows{
	"artifacts": {kind: sourceDocument},
	"asks":      {kind: sourceAsk, replies: sourceComment},
	"comments":  {kind: sourceComment},
	"messages":  {kind: sourceMessage},
	"agents":    {kind: sourceSession},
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
	rows.unheld = route.Sight == SightUntilPrivate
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

func GoingReadSourcesOf(routes []ApiRoute, agentReads func(pattern string) bool) map[string]GoingReadRows {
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
	return sources
}
