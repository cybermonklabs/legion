//go:build testhooks

package core

import (
	"container/list"

	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AgentFrameTimingClosingForTest(v *AgentFrameTiming) int { return v.Closing }

var AgentFrameTimingRelayForTest = AgentFrameTiming.relay

type BroadcastRecoveryForTest = BroadcastRecovery

func CommentListCacheEvictedForTest(v *CommentListCache) int { return v.evicted }

type CommentListCacheForTest = CommentListCache

var CommentListCacheGetForTest = (*CommentListCache).Get

func CommentListCacheHeldForTest(v *CommentListCache) int64 { return v.held }

func CommentListCacheItemsForTest(v *CommentListCache) map[CommentListKey]*list.Element {
	return v.Items
}

func CommentListCacheMuForTest(v *CommentListCache) *sync.Mutex { return &v.mu }

func CommentListCacheOrderForTest(v *CommentListCache) *list.List { return v.Order }

var CommentListCachePutForTest = (*CommentListCache).put

var CommentListContinuedByForTest = (*CommentList).ContinuedBy

type CommentListEntryForTest = commentListEntry

func CommentListEntryKeyForTest(v *commentListEntry) *CommentListKey { return &v.key }

type CommentListForTest = CommentList

var CommentListGzippedForTest = (*CommentList).Gzipped

type CommentListKeyFieldsForTest struct {
	Filter string
	Owner  string
	Trees  bool
}

func CommentListKeyFilterForTest(v *CommentListKey) string { return v.Filter }

func CommentListKeyOwnerForTest(v *CommentListKey) string { return v.Owner }

type CommentListMarkFieldsForTest struct {
	Comment [16]byte
	Seq     int64
	Xmin    uint32
}

type CommentListMarkForTest = CommentListMark

func CommentListPieceDeflatedForTest(v *CommentListPiece) []byte { return v.Deflated }

func CommentListPiecesForTest(v *CommentList) []CommentListPiece { return v.Pieces }

var CommentListPlainForTest = (*CommentList).Plain

func CommentListRowEncodedForTest(v *CommentListRow) []byte { return v.Encoded }

type CommentListRowFieldsForTest struct {
	CreatedAt time.Time
	Encoded   []byte
	Id        string
}

type CommentListRowForTest = CommentListRow

func CommentListRowIdForTest(v *CommentListRow) string { return v.Id }

func CommentListRowsForTest(v *CommentList) []*CommentListRow { return v.Rows }

func CommentListSizeForTest(v *CommentList) int { return v.Size }

type CommentListStampFieldsForTest struct {
	Epoch     int64
	RaisedBy  uint32
	Storage   string
	Watermark int64
}

type CommentListStampForTest = CommentListStamp

type CreateMessageInputForTest = CreateMessageInput

var ErrLiveSocketClosedForTest = errLiveSocketClosed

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

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *CommentListKey {
	return &CommentListKey{Filter: f.Filter, Owner: f.Owner, Trees: f.Trees}
}

func NewCommentListMarkForTest(f CommentListMarkFieldsForTest) *CommentListMark {
	return &CommentListMark{Comment: f.Comment, Seq: f.Seq, Xmin: f.Xmin}
}

func NewCommentListRowForTest(f CommentListRowFieldsForTest) *CommentListRow {
	return &CommentListRow{CreatedAt: f.CreatedAt, Encoded: f.Encoded, Id: f.Id}
}

func NewCommentListStampForTest(f CommentListStampFieldsForTest) *CommentListStamp {
	return &CommentListStamp{Epoch: f.Epoch, RaisedBy: f.RaisedBy, Storage: f.Storage, Watermark: f.Watermark}
}

func NewLiveSocketForTest2(f LiveSocketFieldsForTest) *LiveSocket {
	return &LiveSocket{Closed: f.Closed, Stream: f.Stream}
}

func RosterCacheBuiltForTest(v *RosterCache) *RouteRoster { return &v.built }

func RouteRosterSessionsForTest(v *RouteRoster) []envoy.Session { return v.Sessions }

type ShapedMessageForTest = ShapedMessage

var SubscriptionOwnerColumnForTest = SubscriptionOwnerColumn

var UnsubscribeRequestsForTest = UnsubscribeRequests
