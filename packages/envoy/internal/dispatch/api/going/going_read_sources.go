package going

import (
	"maps"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var goingReadSourcesByHand = map[string]goingkit.GoingReadRows{
	"/api/v2/me":              {Nothing: true},
	"/api/v2/projects":        {Open: true, Projects: true},
	"/api/v2/ci-verification": {IssueQuery: "issue"},
	"/api/v2/repositories/{owner}/{repo}/snippet": {Own: true},
	"/api/v2/snippets":                           {Own: true},
	"/api/v2/agents/{session_id}/stream/history": {},
}

var goingPathItems = map[core.ProjectPath]string{
	core.ProjectPathNone:     "",
	routing.ProjectPathIssue: "",
	core.ProjectPathProject:  "",
	core.ProjectPathSession:  "",
	core.ProjectPathArtifact: sourceDocument,
	core.ProjectPathAsk:      sourceAsk,
	core.ProjectPathComment:  sourceComment,
	core.ProjectPathMessage:  sourceMessage,
}

const goingSessionKey = "session_id"

var goingListedRows = map[string]goingkit.GoingReadRows{
	"artifacts": {Kind: sourceDocument},
	"asks":      {Kind: sourceAsk, Replies: sourceComment},
	"comments":  {Kind: sourceComment},
	"messages":  {Kind: sourceMessage},
	"events":    {Events: true},
}

func goingReadRowsOf(route core.ApiRoute) (goingkit.GoingReadRows, bool) {
	if route.Sight == core.SightDeployment {
		return goingkit.GoingReadRows{Nothing: true}, true
	}
	item, typed := goingPathItems[route.ProjectOf]
	if !typed {
		return goingkit.GoingReadRows{}, false
	}
	rows := goingListedRows[route.Resource]
	rows.Item, rows.ID = item, "id"
	if key := strings.TrimSuffix(strings.TrimPrefix(route.Key, "{"), "}"); key != "" && !strings.ContainsAny(key, "{}/") {
		rows.ID = key
	}
	if rows.ID == goingSessionKey {
		rows.Kind = sourceSession
	}
	rows.Unheld = route.Sight == core.SightUntilPrivate
	rows.Open = route.Sight == core.SightUntilPrivate || route.Sight == core.SightOpenOnly
	rows.Own = route.Sight == core.SightOwn || strings.HasPrefix(route.Pattern, "/api/v2/me/") || strings.HasPrefix(route.Pattern, "/api/v2/settings/")
	switch {
	case route.ProjectOf != core.ProjectPathNone, rows.Own, rows.Open:
		return rows, true
	case route.Sight == core.SightFiltered:
		return rows, route.Kind == core.KindCollection || route.Kind == core.KindLog || route.Kind == core.KindReport
	}
	return goingkit.GoingReadRows{}, false
}

// GoingReadSourcesOf says what an answer from each read the agent may make is made from. batches
// names, for each read that answers many single reads at once, the routes it may answer ("GET
// /api/v1/comments/{id}"), so that each member of its answer is made from what its single read
// is made from.
func GoingReadSourcesOf(routes []core.ApiRoute, agentReads func(pattern string) bool, batches map[string][]string) map[string]goingkit.GoingReadRows {
	sources := make(map[string]goingkit.GoingReadRows)
	for _, route := range routes {
		if route.Method != http.MethodGet || !agentReads(route.Pattern) {
			continue
		}
		if rows, decided := goingReadRowsOf(route); decided {
			sources[route.Pattern] = rows
		}
	}
	maps.Copy(sources, goingReadSourcesByHand)
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	for pattern, names := range batches {
		rows, listed := sources[pattern]
		if !listed {
			continue
		}
		members := &goingkit.GoingReadMembers{Rows: make(map[string]goingkit.GoingReadRows)}
		for _, name := range names {
			route, held := byName[name]
			if !held {
				continue
			}
			members.Patterns = append(members.Patterns, route.Pattern)
			if member, decided := goingReadRowsOf(route); decided {
				members.Rows[route.Pattern] = member
			}
		}
		rows.Members = members
		sources[pattern] = rows
	}
	return sources
}
