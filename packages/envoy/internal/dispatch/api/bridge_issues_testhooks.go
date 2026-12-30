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

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ControllerRuleFaultsForTest = controllerRuleFaults

const ConversationViewForTest = conversationView

type IssueStreamFieldsForTest struct {
	Reader *apiissues.IssueBlock
	S      *server
}

func NewIssueStreamForTest(f IssueStreamFieldsForTest) *apiissues.IssueStream {
	return &apiissues.IssueStream{Reader: f.Reader, S: f.S.Server}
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

var ServerConversationWriteAdmittedForTest = (*server).conversationWriteAdmitted

var ServerAskUsesForTest = (*server).AskUses

func ServerConfiguredNewIssueForTest(v *server, r *http.Request) (core.NewIssueSettings, error) {
	return apiissues.ServerConfiguredNewIssueForTest(&apiissues.Server{Server: v.Server}, r)
}

func ServerDeleteNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return apiissues.ServerDeleteNewIssueSettingsFuncForTest(&apiissues.Server{Server: v.Server})
}

var ServerDeliveryIssueFactsForTest = (*server).DeliveryIssueFacts

var ServerFinishIssueListingForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 []displaymodel.IssueSummary, arg3 bool, arg4 *apiMoveCore.RouteRoster) bool {
	return (&apiissues.Server{Server: apiMoveServer.Server}).FinishIssueListing(arg0, arg1, arg2, arg3, arg4)
}

func ServerGetNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiissues.Server{Server: v.Server}).GetNewIssueSettings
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

func ServerPublishPendingRankOrderForTest(v *server, ctx context.Context) (bool, error) {
	return apiissues.ServerPublishPendingRankOrderForTest(&apiissues.Server{Server: v.Server}, ctx)
}

func ServerPutNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiissues.Server{Server: v.Server}).PutNewIssueSettings
}

var ServerQueryListingAtCutForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any, arg3 func(apiMovePgx.Rows) error) error {
	return (&apiissues.Server{Server: apiMoveServer.Server}).QueryListingAtCut(arg0, arg1, arg2, arg3)
}

var ServerReadIssueForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 model.Actor, arg2 string, arg3 bool, arg4 apiissues.IssueReadParts) (apiMoveCore.IssueDetail, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ReadIssue(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadIssuePageByKeysForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any, arg3 bool, arg4 func(batch *apiMovePgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ReadIssuePageByKeys(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadIssuePageForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiissues.ListingText, arg2 []any, arg3 *apiissues.IssuePage, arg4 bool) ([]displaymodel.IssueSummary, int, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ReadIssuePage(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadRouteRosterForTest = (*server).ReadRouteRoster

var ServerReadVerifiedCloseChecksForTest = (*server).ReadVerifiedCloseChecks

var ServerRepairIssueAsksOnTickForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 *apiMoveTime.Time, arg2 []string) (*apiMoveTime.Time, []string) {
	return (&usecases.Server{Server: apiMoveServer.Server}).RepairIssueAsksOnTick(arg0, arg1, arg2)
}

func ServerReplayStatusChangeFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	return (&apiissues.Server{Server: v.Server}).ReplayStatusChange
}

var ServerRouteRosterOrUnknownForTest = (*server).RouteRosterOrUnknown

var ServerScanIssuePageForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, int, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ScanIssuePage(arg0, arg1, arg2)
}

var ServerScanIssueSummariesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ScanIssueSummaries(arg0, arg1, arg2)
}

var ServerShapeComponentsReasonsForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request, arg1 []displaymodel.IssueSummary) {
	(&apiissues.Server{Server: apiMoveServer.Server}).ShapeComponentsReasons(arg0, arg1)
}

var ServerSinceHorizonForTest = (*server).SinceHorizon

var ServerWriteIssueForTest = (*server).WriteIssue
