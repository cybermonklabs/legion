//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	apiMoveHttp "net/http"
	apiMoveTime "time"

	"net/http"

	"time"

	apiMovePgx "github.com/jackc/pgx/v5"
	pgx "github.com/jackc/pgx/v5"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ControllerRuleFaultsForTest = controllerRuleFaults

type IssueStreamFieldsForTest struct {
	Reader *issues.IssueBlock
	S      *server
}

func NewIssueStreamForTest(f IssueStreamFieldsForTest) *issues.IssueStream {
	return &issues.IssueStream{Reader: f.Reader, S: f.S.Server}
}

func ReplayRecoveredForTest[T core.RecoveryPoint](
	s *server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) core.KeyedReplay {
	return core.ReplayRecovered[T](s.Server, replay)
}

var RunParentStatusRepairAtBootForTest = func(arg0 apiMoveContext.Context, arg1 apiMoveCore.Deps) (*server, error) {
	result0, result1 := usecases.RunParentStatusRepairAtBootForAPI(arg0, arg1)
	return func(state *apiMoveCore.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(result0), result1
}

var ServerDeliveryIssueFactsForTest = (*server).DeliveryIssueFacts

var ServerFinishIssueListingForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 []displaymodel.IssueSummary, arg3 bool, arg4 *apiMoveCore.RouteRoster) bool {
	return (&issues.Server{Server: apiMoveServer.Server}).FinishIssueListing(arg0, arg1, arg2, arg3, arg4)
}

func ServerGetNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).GetNewIssueSettings
}

var ServerInPlainReadSnapshotForTest = (*server).InPlainReadSnapshot

var ServerInReadSnapshotForTest = (*server).InReadSnapshot

func ServerIssueStreamBeforeFetchForTest(v *server) *func(ctx context.Context, fetch int, tx pgx.Tx) error {
	return &v.IssueStreamBeforeFetch
}

func ServerIssueStreamBlockCapForTest(v *server) *int { return &v.IssueStreamBlockCap }

func ServerIssueStreamBlockSizeForTest(v *server) *int { return &v.IssueStreamBlockSize }

func ServerIssueStreamRunForTest(v *server) *int { return &v.IssueStreamRun }

func ServerIssueStreamStatementTimeoutForTest(v *server) *time.Duration {
	return &v.IssueStreamStatementTimeout
}

var ServerListRouteRosterForTest = (*server).ListRouteRoster

var ServerLoadIssueForTest = (*server).LoadIssue

var ServerLoadIssueWithProgressForTest = (*server).LoadIssueWithProgress

func ServerPriorityPageOffForTest(v *server) *bool { return &v.PriorityPageOff }

func ServerPutNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).PutNewIssueSettings
}

var ServerQueryListingAtCutForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any, arg3 func(apiMovePgx.Rows) error) error {
	return (&issues.Server{Server: apiMoveServer.Server}).QueryListingAtCut(arg0, arg1, arg2, arg3)
}

var ServerQueueRouteRosterForTest = (*server).QueueRouteRoster

var ServerReadIssueForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 model.Actor, arg2 string, arg3 bool, arg4 issues.IssueReadParts) (apiMoveCore.IssueDetail, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ReadIssue(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadIssuePageByKeysForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any, arg3 bool, arg4 func(batch *apiMovePgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ReadIssuePageByKeys(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadIssuePageForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 issues.ListingText, arg2 []any, arg3 *issues.IssuePage, arg4 bool) ([]displaymodel.IssueSummary, int, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ReadIssuePage(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadRouteRosterForTest = (*server).ReadRouteRoster

var ServerReadVerifiedCloseChecksForTest = (*server).ReadVerifiedCloseChecks

var ServerRepairIssueAsksOnTickForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 *apiMoveTime.Time, arg2 []string) (*apiMoveTime.Time, []string) {
	return (&usecases.Server{Server: apiMoveServer.Server}).RepairIssueAsksOnTick(arg0, arg1, arg2)
}

func ServerReplayStatusChangeFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	return (&issues.Server{Server: v.Server}).ReplayStatusChange
}

var ServerRouteRosterOrUnknownForTest = (*server).RouteRosterOrUnknown

var ServerScanIssuePageForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, int, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ScanIssuePage(arg0, arg1, arg2)
}

var ServerScanIssueSummariesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ScanIssueSummaries(arg0, arg1, arg2)
}

var ServerShapeComponentsReasonsForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request, arg1 []displaymodel.IssueSummary) {
	(&issues.Server{Server: apiMoveServer.Server}).ShapeComponentsReasons(arg0, arg1)
}

var ServerSinceHorizonForTest = (*server).SinceHorizon

func ServerStatusChangeAfterStepForTest(v *server) *func(ctx context.Context, step int) {
	return &v.StatusChangeAfterStep
}

var ServerSweepClosedIssueAsksTxForTest = (*server).SweepClosedIssueAsksTx

var ServerWriteIssueForTest = (*server).WriteIssue
