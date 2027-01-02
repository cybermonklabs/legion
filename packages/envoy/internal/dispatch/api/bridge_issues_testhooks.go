//go:build testhooks

package api

import (
	"context"

	"net/http"
	"reflect"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ItemUnionArmsForTest(row reflect.Type) map[string]reflect.Type { return itemUnions[row].Arms }

type IssueStreamFieldsForTest struct {
	Reader *lists.IssueBlock
	S      *server
}

func NewIssueStreamForTest(f IssueStreamFieldsForTest) *lists.IssueStream {
	return &lists.IssueStream{Reader: f.Reader, S: f.S.Server}
}

func ServerConfiguredNewIssueForTest(v *server, r *http.Request) (core.NewIssueSettings, error) {
	return apiissues.ServerConfiguredNewIssueForTest(&apiissues.Server{Server: v.Server}, r)
}

func ServerDeleteNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return apiissues.ServerDeleteNewIssueSettingsFuncForTest(&apiissues.Server{Server: v.Server})
}

var ServerFinishIssueListingForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 []displaymodel.IssueSummary, arg3 bool, arg4 *core.RouteRoster) bool {
	return lists.Of(s.Server).FinishIssueListing(arg0, arg1, arg2, arg3, arg4)
}

func ServerGetNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiissues.Server{Server: v.Server}).GetNewIssueSettings
}

var ServerInPlainReadSnapshotForTest = func(s *server, ctx context.Context, read func(pgx.Tx) error) error {
	return lists.Of(s.Server).InPlainReadSnapshot(ctx, read)
}

func ServerIssueStreamBeforeFetchForTest(v *server) *func(ctx context.Context, fetch int, tx pgx.Tx) error {
	return &v.Hooks.IssueStreamBeforeFetch
}

func ServerIssueStreamBlockCapForTest(v *server) *int { return &v.IssueStreamBlockCap }

func ServerIssueStreamBlockSizeForTest(v *server) *int { return &v.IssueStreamBlockSize }

func ServerIssueStreamRunForTest(v *server) *int { return &v.IssueStreamRun }

func ServerIssueStreamStatementTimeoutForTest(v *server) *time.Duration {
	return &v.IssueStreamStatementTimeout
}

var ServerListRouteRosterForTest = (*server).ListRouteRoster

var ServerLoadIssueForTest = func(s *server, ctx context.Context, q core.Queryer, key string) (model.Issue, error) {
	return issuekit.Of(s.Server).LoadIssue(ctx, q, key)
}

var ServerLoadIssueWithProgressForTest = func(s *server, ctx context.Context, q core.Queryer, key string) (model.Issue, model.IssueProgress, error) {
	return issuekit.Of(s.Server).LoadIssueWithProgress(ctx, q, key)
}

func ServerPriorityPageOffForTest(v *server) *bool { return &v.Hooks.PriorityPageOff }

func ServerReadPendingRankOrderForTest(v *server, ctx context.Context, project string) (apiissues.PendingRankOrderForTest, error) {
	return apiissues.ServerReadPendingRankOrderForTest(&apiissues.Server{Server: v.Server}, ctx, project)
}

func ServerPublishRankOrderForTest(v *server, ctx context.Context, pending apiissues.PendingRankOrderForTest) error {
	return apiissues.ServerPublishRankOrderForTest(&apiissues.Server{Server: v.Server}, ctx, pending)
}

func ServerPublishOwedRereadForTest(v *server, ctx context.Context, project string) error {
	return apiissues.ServerPublishOwedRereadForTest(&apiissues.Server{Server: v.Server}, ctx, project)
}

// ServerPublishRankOrdersForTest publishes until no project's order waits.
func ServerPublishRankOrdersForTest(v *server, ctx context.Context) error {
	return apiissues.ServerPublishRankOrdersForTest(&apiissues.Server{Server: v.Server}, ctx)
}

func ServerPutNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiissues.Server{Server: v.Server}).PutNewIssueSettings
}

var ServerQueryListingAtCutForTest = func(s *server, arg0 context.Context, arg1 string, arg2 []any, arg3 func(pgx.Rows) error) error {
	return lists.Of(s.Server).QueryListingAtCut(arg0, arg1, arg2, arg3)
}

var ServerReadIssueForTest = func(s *server, arg0 context.Context, arg1 model.Actor, arg2 string, arg3 bool, arg4 apiissues.IssueReadParts) (apiissues.IssueDetail, error) {
	return (&apiissues.Server{Server: s.Server}).ReadIssue(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadIssuePageByKeysForTest = func(s *server, arg0 context.Context, arg1 string, arg2 []any, arg3 bool, arg4 func(batch *pgx.Batch, keys []string) []string) ([]displaymodel.IssueSummary, error) {
	_, issues, err := lists.Of(s.Server).ReadIssuePageByKeys(core.WithHeldViewer(arg0, *model.ServerViewer), func(context.Context) (string, []any) { return arg1, arg2 }, arg3, arg4)
	return issues, err
}

var ServerReadIssuePageForTest = func(s *server, arg0 context.Context, arg1 lists.ListingText, arg2 []any, arg3 *lists.IssuePage, arg4 bool) ([]displaymodel.IssueSummary, int, error) {
	_, issues, total, err := lists.Of(s.Server).ReadIssuePage(core.WithHeldViewer(arg0, *model.ServerViewer), func(context.Context) (lists.ListingText, []any) { return arg1, arg2 }, arg3, arg4)
	return issues, total, err
}

var ServerReadRouteRosterForTest = (*server).ReadRouteRoster

var ServerRepairIssueAsksOnTickForTest = func(s *server, arg0 context.Context, arg1 *time.Time, arg2 []string) (*time.Time, []string) {
	return (&usecases.Server{Server: s.Server}).RepairIssueAsksOnTick(arg0, arg1, arg2)
}

func ServerReplayStatusChangeFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	return (&apiissues.Server{Server: v.Server}).ReplayStatusChange
}

var ServerRouteRosterOrUnknownForTest = (*server).RouteRosterOrUnknown

var ServerScanIssuePageForTest = func(s *server, arg0 context.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, int, error) {
	_, issues, total, err := lists.Of(s.Server).ScanIssuePage(core.WithHeldViewer(arg0, *model.ServerViewer), func(context.Context) (string, []any) { return arg1, arg2 })
	return issues, total, err
}

var ServerScanIssueSummariesForTest = func(s *server, arg0 context.Context, arg1 string, arg2 []any) ([]displaymodel.IssueSummary, error) {
	_, issues, err := lists.Of(s.Server).ScanIssueSummaries(core.WithHeldViewer(arg0, *model.ServerViewer), func(context.Context) (string, []any) { return arg1, arg2 })
	return issues, err
}

var ServerShapeComponentsReasonsForTest = func(s *server, arg0 *http.Request, arg1 []displaymodel.IssueSummary) {
	lists.Of(s.Server).ShapeComponentsReasons(arg0, arg1)
}

var ServerWriteIssueForTest = func(s *server, ctx context.Context, call core.IssueWriteCall) (issuekit.IssueWriteResult, error) {
	return issuekit.Of(s.Server).WriteIssue(ctx, call)
}
