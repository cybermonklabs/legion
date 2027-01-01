//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	apiMoveDuty "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var NewComparisonReaderForTest = func(apiMoveServer *server, arg0 string, arg1 bool, arg2 map[string]core.RepositoryAnswer) *checkkit.ComparisonReader {
	return checkkit.NewComparisonReader(func() *core.Server {
		if apiMoveServer == nil {
			return nil
		}
		return apiMoveServer.Server
	}(), arg0, arg1, arg2)
}

var OpenAPIObjectFieldsForTest = openAPIObjectFields

var OpenAPIOmitsEmptyForTest = openAPIOmitsEmpty

var ServerBranchWriteForTest = func(s *server) *delivery.BranchWrite { return checkkit.Of(s.Server).BranchWrite() }

func ServerBranchesForTest(v *server) *delivery.Branches { return &v.Branches }

func ServerCheckStatesHooksForTest(v *server) *core.CheckStatesHooks { return &v.CheckStatesHooks }

func ServerCheckStatesScheduleForTest(v *server) *core.CheckStatesSchedule {
	return &v.CheckStatesSchedule
}

var ServerCiReadBoundForTest = func(s *server, ctx context.Context) (context.Context, context.CancelFunc) {
	return checkkit.Of(s.Server).CiReadBound(ctx)
}

var ServerDeriveCIResultsForTest = func(s *server, ctx context.Context, reader *checkkit.ComparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *checkkit.CiGate) (map[string]map[checkkit.CiHeadKey]*model.CheckCI, error) {
	return checkkit.Of(s.Server).DeriveCIResults(ctx, reader, issueKey, checks, gate)
}

var ServerReadCIRunsForTest = func(s *server, ctx context.Context, head delivery.NewestHead, names map[string]struct{}) core.CiHeadRead {
	return checkkit.Of(s.Server).ReadCIRuns(ctx, head, names)
}

func ServerRecordSpecCheckResultFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&checks.Server{Server: v.Server}).RecordSpecCheckResult
}

func ServerResultsClaimedForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.Hooks.ResultsClaimed
}

func ServerResultsClaimingForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.Hooks.ResultsClaiming
}

func ServerResultsClockForTest(v *server) *func() time.Time { return &v.ResultsClock }

var ServerResultsNowForTest = func(s *server) time.Time { return checkkit.Of(s.Server).ResultsNow() }

func ServerResultsReadingThroughForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.Hooks.ResultsReadingThrough
}

func ServerResultsStoredForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.Hooks.ResultsStored
}

var ServerRunCheckStatesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveDuty.Leases, arg2 <-chan struct{}) {
	(&apidelivery.Server{Server: apiMoveServer.Server}).RunCheckStates(arg0, arg1, arg2)
}

func ServerStoredHeadsReadContextForTest(v *server) *func(ctx context.Context, repo string, sha string) context.Context {
	return &v.Hooks.StoredHeadsReadContext
}
