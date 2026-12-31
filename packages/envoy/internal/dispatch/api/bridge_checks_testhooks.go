//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	apiMoveDuty "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var NewComparisonReaderForTest = func(apiMoveServer *server, arg0 string, arg1 bool, arg2 map[string]core.RepositoryAnswer) *core.ComparisonReader {
	return core.NewComparisonReader(func() *core.Server {
		if apiMoveServer == nil {
			return nil
		}
		return apiMoveServer.Server
	}(), arg0, arg1, arg2)
}

var OpenAPIObjectFieldsForTest = openAPIObjectFields

var OpenAPIOmitsEmptyForTest = openAPIOmitsEmpty

var ServerBranchWriteForTest = (*server).BranchWrite

func ServerBranchesForTest(v *server) *delivery.Branches { return &v.Branches }

func ServerCheckStatesHooksForTest(v *server) *core.CheckStatesHooks { return &v.CheckStatesHooks }

func ServerCheckStatesScheduleForTest(v *server) *core.CheckStatesSchedule {
	return &v.CheckStatesSchedule
}

var ServerCiReadBoundForTest = (*server).CiReadBound

var ServerDeriveCIResultsForTest = (*server).DeriveCIResults

var ServerReadCIRunsForTest = (*server).ReadCIRuns

func ServerRecordSpecCheckResultFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&checks.Server{Server: v.Server}).RecordSpecCheckResult
}

func ServerResultsClaimedForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsClaimed
}

func ServerResultsClaimingForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsClaiming
}

func ServerResultsClockForTest(v *server) *func() time.Time { return &v.ResultsClock }

var ServerResultsNowForTest = (*server).ResultsNow

func ServerResultsReadingThroughForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsReadingThrough
}

func ServerResultsStoredForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.ResultsStored
}

var ServerRunCheckStatesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveDuty.Leases, arg2 <-chan struct{}) {
	(&apidelivery.Server{Server: apiMoveServer.Server}).RunCheckStates(arg0, arg1, arg2)
}

func ServerStoredHeadsReadContextForTest(v *server) *func(ctx context.Context, repo string, sha string) context.Context {
	return &v.StoredHeadsReadContext
}
