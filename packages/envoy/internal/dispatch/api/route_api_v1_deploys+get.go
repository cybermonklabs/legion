package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
<<<<<<< 05a4f6ee
	Method:     http.MethodGet,
	Pattern:    "/api/v1/deploys",
	Auth:       authAny,
	Sight:      sightOpenOnly,
	OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:  http.MethodGet,
	Pattern: "/api/v1/deploys",
	Auth:    authAny,
=======
	Method:  http.MethodGet,
	Pattern: "/api/v1/deploys",
	Auth:    authAny,
	Sight:   sightUntilPrivate,
>>>>>>> origin/legion/i19-e812
	Description: "Read each program's current deploy in ?repo=owner/repo, ordered by program, with its source, writer and known or unknown workflow run attempt, and the generation, image_digest and config_fingerprint its sender gave, each absent where it gave none." +
		"\n\n" +
		"dispatch deploys reads {repo, deploys}, with one current row per program in program order. Each row " +
		"gives the build, deploy time, source, writer and URL. Delivery rows also give the run ID and the " +
		"actual run attempt, or an unknown attempt.",
	Handler:   (*server).listDeploys,
	Successor: successorIs(http.MethodGet, "/deploys"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: deploysResponse{}, Params: deploysQuery{},
	},
})
