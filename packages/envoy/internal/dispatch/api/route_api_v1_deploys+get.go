package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/deploys",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightUntilPrivate,
	Description: "Read each program's current deploy in ?repo=owner/repo, ordered by program, with its source, writer and known or unknown workflow run attempt, and the generation, image_digest and config_fingerprint its sender gave, each absent where it gave none. program, origin_repository_id, run_id, run_attempt and record_key together read instead the one row that durable Apply key names, with its receipt and its order_outcome, and answer no row where the key holds none; any of the five without the others is 400 DEPLOY_INPUT." +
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
