package api

import (
	"maps"
	"net/http"
	"strings"
	"sync"
)

type goingReadRows struct {
	kind, id, replies, item, issueQuery          string
	nothing, events, unheld, open, own, projects bool
}

var goingReadSourcesByHand = map[string]goingReadRows{
	"/api/v1/whoami":          {nothing: true},
	"/api/v2/me":              {nothing: true},
	"/api/v2/projects":        {nothing: true, unheld: true, open: true, projects: true},
	"/api/v1/agents":          {kind: sourceSession, id: "session_id", unheld: true, open: true},
	"/api/v2/ci-verification": {issueQuery: "issue"},
	"/api/v2/repositories/{owner}/{repo}/snippet": {own: true},
}

var goingPathItems = map[projectPath]string{
	projectPathNone:     "",
	projectPathIssue:    "",
	projectPathProject:  "",
	projectPathSession:  "",
	projectPathArtifact: sourceDocument,
	projectPathAsk:      sourceAsk,
	projectPathComment:  sourceComment,
	projectPathMessage:  sourceMessage,
}

var goingListedRows = map[string]goingReadRows{
	"artifacts": {kind: sourceDocument},
	"asks":      {kind: sourceAsk, replies: sourceComment},
	"comments":  {kind: sourceComment},
	"messages":  {kind: sourceMessage},
	"agents":    {kind: sourceSession},
	"events":    {events: true},
}

func goingReadRowsOf(route apiRoute) (goingReadRows, bool) {
	if route.Sight == sightDeployment {
		return goingReadRows{nothing: true}, true
	}
	item, typed := goingPathItems[route.ProjectOf]
	if !typed {
		return goingReadRows{}, false
	}
	rows := goingListedRows[route.Resource]
	rows.item, rows.id = item, "id"
	if key := strings.TrimSuffix(strings.TrimPrefix(route.Key, "{"), "}"); key != "" && !strings.ContainsAny(key, "{}/") {
		rows.id = key
	}
	rows.unheld = route.Sight == sightUntilPrivate
	rows.open = route.Sight == sightUntilPrivate || route.Sight == sightOpenOnly
	rows.own = route.Sight == sightOwn || strings.HasPrefix(route.Pattern, "/api/v2/me/") || strings.HasPrefix(route.Pattern, "/api/v2/settings/")
	switch {
	case route.ProjectOf != projectPathNone, rows.own, rows.open:
		return rows, true
	case route.Sight == sightFiltered:
		return rows, route.Kind == kindCollection || route.Kind == kindLog || route.Kind == kindReport
	}
	return goingReadRows{}, false
}

var goingReadSources = sync.OnceValue(func() map[string]goingReadRows {
	sources := make(map[string]goingReadRows)
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet || !goingAgentReadRoute(route.Pattern) {
			continue
		}
		if rows, decided := goingReadRowsOf(route); decided {
			sources[route.Pattern] = rows
		}
	}
	maps.Copy(sources, goingReadSourcesByHand)
	return sources
})
