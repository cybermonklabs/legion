package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/deploys",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightOpenOnly,
	OwnerRules: []store.OwnerRule{store.OwnerListsDeploys},
	Description: "Read each program's current deploy in ?repo=owner/repo, ordered by program, with its source, writer and known or unknown workflow run attempt, and the generation, image_digest and config_fingerprint its sender gave, each absent where it gave none. program, origin_repository_id, run_id, run_attempt and record_key together read instead the one row that durable Apply key names, with its receipt and its order_outcome, and answer no row where the key holds none; any of the five without the others is 400 DEPLOY_INPUT." +
		" Where only projects hidden from the caller name the repository, it is answered as one with no deploys." +
		"\n\n" +
		"dispatch deploys reads {repo, deploys}, with one current row per program in program order. Each row " +
		"gives the build, deploy time, source, writer and URL. Delivery rows also give the run ID and the " +
		"actual run attempt, or an unknown attempt.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listDeploys(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/deploys"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: deploysResponse{}, Params: deploysQuery{},
	},
})
