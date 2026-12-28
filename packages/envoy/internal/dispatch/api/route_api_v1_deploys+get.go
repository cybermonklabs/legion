package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
	Method:     http.MethodGet,
	Pattern:    "/api/v1/deploys",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightOpenOnly,
	Description: "Read each program's current deploy that this caller may read in ?repo=owner/repo, ordered by program, with its source, writer and known or unknown workflow run attempt, and the generation, image_digest and config_fingerprint its sender gave, each absent where it gave none." +
		"\n\n" +
		"dispatch deploys reads {repo, deploys}, with one current row per program in program order. Each row " +
		"gives the build, deploy time, source, writer and URL. Delivery rows also give the run ID and the " +
		"actual run attempt, or an unknown attempt. A repository whose records this caller may not read " +
		"answers as one with no deploy does.",
	Handler:   (*server).listDeploys,
	Successor: successorIs(http.MethodGet, "/deploys"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: deploysResponse{}, Params: deploysQuery{},
	},
})
