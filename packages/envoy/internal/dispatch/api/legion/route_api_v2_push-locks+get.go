package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/push-locks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered, OnRequestPool: true,
		Resource: "push-locks", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The branches of repository that running CI fixes hold, by issue and then ref. A CI fix holds the head " +
			"branch of the pull request of the implementation whose check failed, from when Dispatch starts the fix until " +
			"the fix reports or stops being its task's current attempt; until then only the agent of the fix's open launch " +
			"pushes to that branch, and `legion git` refuses every other agent's push to it. Each lock names its " +
			"repository, its ref (refs/heads/<branch>), its issue, the fix's task and attempt, the failed check, the " +
			"attempt of the implementation that failed, and caller_holds: whether the caller is the session of the fix's " +
			"open launch, proven by its own credential. ref, which may repeat, keeps only the locks of the refs it names. " +
			"The locks of an issue whose project the caller does not see are left out. repository is owner/name; a missing " +
			"repository, one that is no owner/name, or a ref that does not start refs/ is 400 INVALID_QUERY.",
		Handler:  (&Server{Server: s}).getPushLocks,
		Query:    pushLocksQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: pushLocksV2{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.PushLocksQueryInvalid, Code: apicode.InvalidQuery}},
	}
})
