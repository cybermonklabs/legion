//go:build testhooks

package core

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AcceptedDeliveryForTest = AcceptedDelivery

func AgentFrameTimingClosingForTest(v *AgentFrameTiming) int { return v.Closing }

var AgentFrameTimingRelayForTest = AgentFrameTiming.relay

var BodyPersonMentionsForTest = bodyPersonMentions

type BroadcastRecoveryForTest = BroadcastRecovery

func CommentListCacheEvictedForTest(v *CommentListCache) int { return v.evicted }

type CommentListCacheForTest = CommentListCache

var CommentListCacheGetForTest = (*CommentListCache).get

func CommentListCacheHeldForTest(v *CommentListCache) int64 { return v.held }

func CommentListCacheItemsForTest(v *CommentListCache) map[CommentListKey]*list.Element {
	return v.Items
}

func CommentListCacheMuForTest(v *CommentListCache) *sync.Mutex { return &v.mu }

func CommentListCacheOrderForTest(v *CommentListCache) *list.List { return v.Order }

var CommentListCachePutForTest = (*CommentListCache).put

var CommentListContinuedByForTest = (*commentList).continuedBy

type CommentListEntryForTest = commentListEntry

func CommentListEntryKeyForTest(v *commentListEntry) *CommentListKey { return &v.key }

type CommentListForTest = commentList

var CommentListGzippedForTest = (*commentList).gzipped

type CommentListKeyFieldsForTest struct {
	Filter string
	Owner  string
	Trees  bool
}

func CommentListKeyFilterForTest(v *CommentListKey) string { return v.filter }

func CommentListKeyOwnerForTest(v *CommentListKey) string { return v.owner }

type CommentListMarkFieldsForTest struct {
	Comment [16]byte
	Seq     int64
	Xmin    uint32
}

type CommentListMarkForTest = commentListMark

func CommentListPieceDeflatedForTest(v *commentListPiece) []byte { return v.deflated }

func CommentListPiecesForTest(v *commentList) []commentListPiece { return v.pieces }

var CommentListPlainForTest = (*commentList).plain

func CommentListRowEncodedForTest(v *commentListRow) []byte { return v.encoded }

type CommentListRowFieldsForTest struct {
	CreatedAt time.Time
	Encoded   []byte
	Id        string
}

type CommentListRowForTest = commentListRow

func CommentListRowIdForTest(v *commentListRow) string { return v.id }

func CommentListRowsForTest(v *commentList) []*commentListRow { return v.rows }

func CommentListSizeForTest(v *commentList) int { return v.size }

type CommentListStampFieldsForTest struct {
	Epoch     int64
	RaisedBy  uint32
	Storage   string
	Watermark int64
}

type CommentListStampForTest = commentListStamp

func CommentPartiesNamedForTest(v *CommentParties) bool { return v.named }

var CommentPartiesOfForTest = commentPartiesOf

func CommentPartiesPeopleForTest(v *CommentParties) []string { return v.People }

func CommentPartiesTargetsForTest(v *CommentParties) []string { return v.Targets }

var CommentStoreWriteRowNodeForTest = CommentStoreWrite.RowNode

type CreateMessageInputForTest = CreateMessageInput

var ErrLiveSocketClosedForTest = errLiveSocketClosed

var EventGapRereadDueForTest = (*eventGapReread).due

type EventGapRereadForTest = eventGapReread

var EventGapRereadScheduleForTest = (*eventGapReread).schedule

var EventGapRereadStopForTest = (*eventGapReread).stop

func EventGapRereadTimerForTest(v *eventGapReread) clock.Timer { return v.timer }

func EventGapRereadWaitForTest(v *eventGapReread) time.Duration { return v.wait }

const EventRelayGapMinForTest = eventRelayGapMin

const EventRelayRetryForTest = EventRelayRetry

func EventStreamRelayAfterReadForTest(v *EventStreamRelay) *func(safe int64, gap events.Gap) {
	return &v.afterRead
}

func EventStreamRelayAroundPageForTest(v *EventStreamRelay) *func() (ended func()) {
	return &v.aroundPage
}

func EventStreamRelayClockForTest(v *EventStreamRelay) *clock.Clock { return &v.clock }

func EventStreamRelayGapFallbackForTest(v *EventStreamRelay) *time.Duration { return &v.gapFallback }

func EventStreamRelayLagEveryForTest(v *EventStreamRelay) *time.Duration { return &v.lagEvery }

var EventStreamRelayMeasureLagForTest = (*EventStreamRelay).measureLag

func EventStreamRelayStartingForTest(v *EventStreamRelay) chan struct{} { return v.starting }

func EventStreamRelayStartsReadForTest(v *EventStreamRelay) int { return v.startsRead }

var EventStreamRelayWindowForTest = (*EventStreamRelay).window

var GapRereadNowForTest = gapRereadNow

func HubGenerationConnsForTest(v *hubGeneration) map[deliveryLiveConn]map[string]*deliverySub {
	return v.conns
}

var LiveSocketAwaitPongForTest = (*LiveSocket).AwaitPong

const LiveSocketCloseWaitForTest = LiveSocketCloseWait

var LiveSocketEndedForTest = (*LiveSocket).Ended

type LiveSocketFieldsForTest struct {
	Closed chan struct{}
	Stream chan LiveStreamFrame
}

var LiveSocketOverflowedForTest = (*LiveSocket).overflowed

func LiveSocketOverflowedFuncForTest(v *LiveSocket) func() bool { return v.overflowed }

const LiveSocketQueueForTest2 = LiveSocketQueue

var LiveSocketSetWaitForTest = (*LiveSocketSet).Wait

func LiveSocketSetWaitFuncForTest(v *LiveSocketSet) func() { return v.Wait }

func LiveSocketStopReadDeadlineFuncForTest(v *LiveSocket) func() { return v.StopReadDeadline }

const LiveSocketWriteWaitForTest = liveSocketWriteWait

type LiveStreamFrameForTest = LiveStreamFrame

type LiveSubscriptionStreamForTest = LiveSubscriptionStream

const MaxDeliveryWindowForTest = maxDeliveryWindow

const MaxEventPageForTest = MaxEventPage

var NewCommentListForTest = newCommentList

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *CommentListKey {
	return &CommentListKey{filter: f.Filter, owner: f.Owner, trees: f.Trees}
}

func NewCommentListMarkForTest(f CommentListMarkFieldsForTest) *commentListMark {
	return &commentListMark{comment: f.Comment, seq: f.Seq, xmin: f.Xmin}
}

func NewCommentListRowForTest(f CommentListRowFieldsForTest) *commentListRow {
	return &commentListRow{createdAt: f.CreatedAt, encoded: f.Encoded, id: f.Id}
}

func NewCommentListStampForTest(f CommentListStampFieldsForTest) *commentListStamp {
	return &commentListStamp{Epoch: f.Epoch, RaisedBy: f.RaisedBy, Storage: f.Storage, Watermark: f.Watermark}
}

func LiveSocketWriteDeliveredForTest(v *LiveSocket, ctx context.Context, frame LiveEventFrame, event int64) bool {
	return v.writeFrame(ctx, liveDeliveredFrame{frame: frame, event: event})
}

func NewLiveSocketForTest2(f LiveSocketFieldsForTest) *LiveSocket {
	return &LiveSocket{Closed: f.Closed, Stream: f.Stream}
}

const OwnAgentReplyLockRootForTest = ownAgentReplyLockRoot

var ReadOwnerCommentsAmongForTest = readOwnerCommentsAmong

type RelayGenerationForTest = relayGeneration

func RelayGenerationWakeForTest(v *relayGeneration) chan struct{} { return v.wake }

type ReplyBlockReadForTest = ReplyBlockRead

func RosterCacheBuiltForTest(v *RosterCache) *RouteRoster { return &v.built }

func RouteRosterSessionsForTest(v *RouteRoster) []envoy.Session { return v.Sessions }

type ShapedMessageForTest = ShapedMessage

type SubscriberForTest = Subscriber

var SubscriptionOwnerColumnForTest = SubscriptionOwnerColumn

type SubscriptionRemovedPayloadForTest = SubscriptionRemovedPayload

var UnsubscribeRequestsForTest = UnsubscribeRequests

type UserAgentStatesForTest = UserAgentStates
