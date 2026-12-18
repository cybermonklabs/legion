package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightUntilPrivate,
	Description: "List projects. A project with a default repository carries it as default_repo, and a project with none carries no default_repo. Each project carries proven_sessions, true while its proven-sessions setting is on (PUT and DELETE /api/v1/projects/{key}/proven-sessions). A project's default assignee is not listed here: GET /api/v1/settings/project-default-assignees reads it, with the person scope. Each project carries rank_order, priority_first (resolved priority, then board rank) or board_rank_alone (board rank only); a project with no stored value reports priority_first, no route writes the setting in this release, and a client reads an older answer with no rank_order as priority_first." +
		" Projects sort by key. Each row has key, name, open_asks, gated_steps, proven_sessions, and " +
		"created_at. default_repo is present only when the project has a default repository.",
	Handler:   (*server).listProjects,
	Successor: successorIs(http.MethodGet, "/projects"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: []model.Project{}},
})
