//go:build testhooks

package messagekit

import (
	"container/list"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CommentListCacheEvictedForTest(v *CommentListCache) int { return v.Evicted }

type CommentListCacheForTest = CommentListCache

var CommentListCacheGetForTest = (*CommentListCache).Get

func CommentListCacheHeldForTest(v *CommentListCache) int64 { return v.Held }

func CommentListCacheItemsForTest(v *CommentListCache) map[CommentListKey]*list.Element {
	return v.Items
}

func CommentListCacheMuForTest(v *CommentListCache) *sync.Mutex { return &v.Mu }

func CommentListCacheOrderForTest(v *CommentListCache) *list.List { return v.Order }

var CommentListContinuedByForTest = (*CommentList).ContinuedBy

type CommentListEntryForTest = CommentListEntry

func CommentListEntryKeyForTest(v *CommentListEntry) *CommentListKey { return &v.key }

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

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *CommentListKey {
	return &CommentListKey{Filter: f.Filter, Owner: f.Owner, Trees: f.Trees, Schema: pmdoc.ServedSchema()}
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

const OwedIndexesReadWholeForTest = owedIndexesReadWhole
