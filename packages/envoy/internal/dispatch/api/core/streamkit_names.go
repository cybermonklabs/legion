package core

import (
	"context"
	"encoding/json"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/streamkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// These names go when their last user names them in core/streamkit.
type (
	AgentFrameTiming       = streamkit.AgentFrameTiming
	DeliveryLiveResume     = streamkit.DeliveryLiveResume
	DeliveryLiveRevs       = streamkit.DeliveryLiveRevs
	DeliveryLiveView       = streamkit.DeliveryLiveView
	DeliverySubscription   = streamkit.DeliverySubscription
	EventCursorBarrier     = streamkit.EventCursorBarrier
	EventWriteProgress     = streamkit.EventWriteProgress
	EventsLiveResume       = streamkit.EventsLiveResume
	HubClock               = streamkit.HubClock
	HubTimer               = streamkit.HubTimer
	LegionBoardResponse    = streamkit.LegionBoardResponse
	LegionIssueResponse    = streamkit.LegionIssueResponse
	LiveAgentFrame         = streamkit.LiveAgentFrame
	LiveEventFrame         = streamkit.LiveEventFrame
	LiveKind               = streamkit.LiveKind
	LiveSocket             = streamkit.LiveSocket
	LiveSocketHooks        = streamkit.LiveSocketHooks
	LiveSocketRead         = streamkit.LiveSocketRead
	LiveSocketSet          = streamkit.LiveSocketSet
	LiveSocketShut         = streamkit.LiveSocketShut
	LiveStreamFrame        = streamkit.LiveStreamFrame
	LiveStreamer           = streamkit.LiveStreamer
	LiveSub                = streamkit.LiveSub
	LiveSubscription       = streamkit.LiveSubscription
	LiveSubscriptionStream = streamkit.LiveSubscriptionStream
	LiveView               = streamkit.LiveView
	NatsExitWait           = streamkit.NatsExitWait
	QueuedLiveEvent        = streamkit.QueuedLiveEvent
	StreamedLiveSub        = streamkit.StreamedLiveSub
	deliveryHubNote        = streamkit.DeliveryHubNote
	deliveryLiveConn       = streamkit.DeliveryLiveConn
	deliveryLiveEncoded    = streamkit.DeliveryLiveEncoded
	deliveryLiveValue      = streamkit.DeliveryLiveValue
	deliveryRecomputeTimes = streamkit.DeliveryRecomputeTimes
	deliveryViewRead       = streamkit.DeliveryViewRead
	generationTestHooks    = streamkit.GenerationTestHooks
	hubEventLog            = streamkit.HubEventLog
	hubHeard               = streamkit.HubHeard
	hubInbox               = streamkit.HubInbox
	hubTestHooks           = streamkit.HubTestHooks
	legionBoardIssue       = streamkit.LegionBoardIssue
	legionBoardPopulation  = streamkit.LegionBoardPopulation
	legionIssueRead        = streamkit.LegionIssueRead
)

const (
	LegionBoardView         = streamkit.LegionBoardView
	LiveSocketCloseWait     = streamkit.LiveSocketCloseWait
	LiveSocketQueue         = streamkit.LiveSocketQueue
	MaxEpochMillis          = streamkit.MaxEpochMillis
	deliveryCauseChange     = streamkit.DeliveryCauseChange
	deliveryCauseSubscribe  = streamkit.DeliveryCauseSubscribe
	deliveryLivePage        = streamkit.DeliveryLivePage
	deliveryLiveRetry       = streamkit.DeliveryLiveRetry
	deliveryLiveSeq         = streamkit.DeliveryLiveSeq
	deliveryMarkConnected   = streamkit.DeliveryMarkConnected
	deliveryMarkEvent       = streamkit.DeliveryMarkEvent
	deliveryMarkEventsReset = streamkit.DeliveryMarkEventsReset
	deliveryMarkLegionRun   = streamkit.DeliveryMarkLegionRun
	deliveryMarkLegionState = streamkit.DeliveryMarkLegionState
	deliveryMarkRetry       = streamkit.DeliveryMarkRetry
	legionIssueView         = streamkit.LegionIssueView
	legionLookUpLimit       = streamkit.LegionLookUpLimit
	subViewerReads          = streamkit.SubViewerReads
	viewMaxWait             = streamkit.ViewMaxWait
	viewQuiet               = streamkit.ViewQuiet
	viewReadsAtOnce         = streamkit.ViewReadsAtOnce
)

var (
	errViewLeft = streamkit.ErrViewLeft
)

func AgentStreamSessionID(raw string) (string, string) {
	return streamkit.AgentStreamSessionID(raw)
}

func AttachEventTrees(events []model.Event, reader *texttrees.Reader) {
	streamkit.AttachEventTrees(events, reader)
}

func DaemonWaitOf(key string, stored json.RawMessage) *legion.WaitDetail {
	return streamkit.DaemonWaitOf(key, stored)
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	return streamkit.EncodeLiveEvent(event)
}

func EqualStringPointers(a *string, b *string) bool {
	return streamkit.EqualStringPointers(a, b)
}

func FilterLegionAdmission(admission *legion.Admission, seen map[string]bool, p0 map[string]bool) map[string]bool {
	return streamkit.FilterLegionAdmission(admission, seen, p0)
}

func LegionAdmissionIssueKeys(admission *legion.Admission) []string {
	return streamkit.LegionAdmissionIssueKeys(admission)
}

func LegionBoardCompute(p *streamkit.LegionBoardPopulation, now time.Time) streamkit.LegionBoardResponse {
	return streamkit.LegionBoardCompute(p, now)
}

func LegionNotConfigured(version wirekit.ApiVersion) string {
	return streamkit.LegionNotConfigured(version)
}

func LiveRefusal(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	return streamkit.LiveRefusal(sub, code, message)
}

func P0SlotHolders(ctx context.Context, q store.Queryer, admissions ...*legion.Admission) (map[string]bool, error) {
	return streamkit.P0SlotHolders(ctx, q, admissions...)
}

func childStartWait(answer *streamkit.LegionIssueResponse, admission *legion.Admission, blocked bool, reason string) (string, string) {
	return streamkit.ChildStartWait(answer, admission, blocked, reason)
}

func deliveryLiveRevisionWithout(value json.RawMessage, excluded []string) (string, error) {
	return streamkit.DeliveryLiveRevisionWithout(value, excluded)
}

func diffDeliveryBody(next streamkit.DeliveryLiveEncoded, held streamkit.DeliveryLiveRevs) (streamkit.DeliveryLiveDelta, bool) {
	return streamkit.DiffDeliveryBody(next, held)
}

func eventPayloadTexts(event model.Event, visit streamkit.EventTextVisit) {
	streamkit.EventPayloadTexts(event, visit)
}

func holdLegionIssueToSight(ctx context.Context, q store.Queryer, key string, waiting []string, state *streamkit.LegionIssueState) error {
	return streamkit.HoldLegionIssueToSight(ctx, q, key, waiting, state)
}

func invalidLiveView(code apicode.Code, message string) *dispatchwire.LiveError {
	return streamkit.InvalidLiveView(code, message)
}

func legionIssueStateOf(key string, current legion.IssueCurrent) *streamkit.LegionIssueState {
	return streamkit.LegionIssueStateOf(key, current)
}

func liveReadRefusal(err error) (apicode.Code, string, bool) {
	return streamkit.LiveReadRefusal(err)
}

func readDaemonRead(ctx context.Context, tx pgx.Tx, project string, reader model.Viewer, misses bool) (*streamkit.LegionBoardDaemonRead, error) {
	return streamkit.ReadDaemonRead(ctx, tx, project, reader, misses)
}

func readLegionBoardSetting(ctx context.Context, pool *store.Pool, project string) ([]string, error) {
	return streamkit.ReadLegionBoardSetting(ctx, pool, project)
}

func recomputeMarks(marks map[string]int) string {
	return streamkit.RecomputeMarks(marks)
}
