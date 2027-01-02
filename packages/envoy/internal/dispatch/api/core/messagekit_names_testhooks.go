//go:build testhooks

package core

import (
	"container/list"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/messagekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/messagekit.
type (
	CommentListCacheForTest          = messagekit.CommentListCacheForTest
	CommentListEntryForTest          = messagekit.CommentListEntryForTest
	CommentListForTest               = messagekit.CommentListForTest
	CommentListKeyFieldsForTest      = messagekit.CommentListKeyFieldsForTest
	CommentListMarkFieldsForTest     = messagekit.CommentListMarkFieldsForTest
	CommentListMarkForTest           = messagekit.CommentListMarkForTest
	CommentListRowFieldsForTest      = messagekit.CommentListRowFieldsForTest
	CommentListRowForTest            = messagekit.CommentListRowForTest
	CommentListStampFieldsForTest    = messagekit.CommentListStampFieldsForTest
	CommentListStampForTest          = messagekit.CommentListStampForTest
	CommentWriteResponseForTest      = messagekit.CommentWriteResponseForTest
	IssueCommentFieldsForTest        = messagekit.IssueCommentFieldsForTest
	OpenApprovalRequestFieldsForTest = messagekit.OpenApprovalRequestFieldsForTest
	OpenApprovalRequestForTest       = messagekit.OpenApprovalRequestForTest
)

const (
	LatestReviewsOrderForTest   = messagekit.LatestReviewsOrderForTest
	LatestReviewsSelectForTest  = messagekit.LatestReviewsSelectForTest
	OwedIndexesReadWholeForTest = messagekit.OwedIndexesReadWholeForTest
)

var (
	CommentListCacheGetForTest            = messagekit.CommentListCacheGetForTest
	CommentListContinuedByForTest         = messagekit.CommentListContinuedByForTest
	CommentListGzippedForTest             = messagekit.CommentListGzippedForTest
	CommentListPlainForTest               = messagekit.CommentListPlainForTest
	MessageDeliveryOfForTest              = messagekit.MessageDeliveryOfForTest
	OpenApprovalAsksAtCutStatementForTest = messagekit.OpenApprovalAsksAtCutStatementForTest
	OpenApprovalAsksStatementForTest      = messagekit.OpenApprovalAsksStatementForTest
	PastWaitingOnStatementForTest         = messagekit.PastWaitingOnStatementForTest
	ScanOpenApprovalRequestsForTest       = messagekit.ScanOpenApprovalRequestsForTest
)

func CommentListCacheEvictedForTest(v *messagekit.CommentListCache) int {
	return messagekit.CommentListCacheEvictedForTest(v)
}

func CommentListCacheHeldForTest(v *messagekit.CommentListCache) int64 {
	return messagekit.CommentListCacheHeldForTest(v)
}

func CommentListCacheItemsForTest(v *messagekit.CommentListCache) map[messagekit.CommentListKey]*list.Element {
	return messagekit.CommentListCacheItemsForTest(v)
}

func CommentListCacheMuForTest(v *messagekit.CommentListCache) *sync.Mutex {
	return messagekit.CommentListCacheMuForTest(v)
}

func CommentListCacheOrderForTest(v *messagekit.CommentListCache) *list.List {
	return messagekit.CommentListCacheOrderForTest(v)
}

func CommentListEntryKeyForTest(v *messagekit.CommentListEntry) *messagekit.CommentListKey {
	return messagekit.CommentListEntryKeyForTest(v)
}

func CommentListKeyFilterForTest(v *messagekit.CommentListKey) string {
	return messagekit.CommentListKeyFilterForTest(v)
}

func CommentListKeyOwnerForTest(v *messagekit.CommentListKey) string {
	return messagekit.CommentListKeyOwnerForTest(v)
}

func CommentListPieceDeflatedForTest(v *messagekit.CommentListPiece) []byte {
	return messagekit.CommentListPieceDeflatedForTest(v)
}

func CommentListPiecesForTest(v *messagekit.CommentList) []messagekit.CommentListPiece {
	return messagekit.CommentListPiecesForTest(v)
}

func CommentListRowEncodedForTest(v *messagekit.CommentListRow) []byte {
	return messagekit.CommentListRowEncodedForTest(v)
}

func CommentListRowIdForTest(v *messagekit.CommentListRow) string {
	return messagekit.CommentListRowIdForTest(v)
}

func CommentListRowsForTest(v *messagekit.CommentList) []*messagekit.CommentListRow {
	return messagekit.CommentListRowsForTest(v)
}

func CommentListSizeForTest(v *messagekit.CommentList) int {
	return messagekit.CommentListSizeForTest(v)
}

func NewCommentListKeyForTest(f messagekit.CommentListKeyFieldsForTest) *messagekit.CommentListKey {
	return messagekit.NewCommentListKeyForTest(f)
}

func NewCommentListMarkForTest(f messagekit.CommentListMarkFieldsForTest) *messagekit.CommentListMark {
	return messagekit.NewCommentListMarkForTest(f)
}

func NewCommentListRowForTest(f messagekit.CommentListRowFieldsForTest) *messagekit.CommentListRow {
	return messagekit.NewCommentListRowForTest(f)
}

func NewCommentListStampForTest(f messagekit.CommentListStampFieldsForTest) *messagekit.CommentListStamp {
	return messagekit.NewCommentListStampForTest(f)
}

func NewIssueCommentForTest(f messagekit.IssueCommentFieldsForTest) *messagekit.IssueComment {
	return messagekit.NewIssueCommentForTest(f)
}

func NewOpenApprovalRequestForTest(f messagekit.OpenApprovalRequestFieldsForTest) *messagekit.OpenApprovalRequest {
	return messagekit.NewOpenApprovalRequestForTest(f)
}

func OpenApprovalRequestDocumentsForTest(v *messagekit.OpenApprovalRequest) *[]model.AskApprovalDocument {
	return messagekit.OpenApprovalRequestDocumentsForTest(v)
}

func OpenApprovalRequestDocumentsUnknownForTest(v *messagekit.OpenApprovalRequest) bool {
	return messagekit.OpenApprovalRequestDocumentsUnknownForTest(v)
}

func OpenApprovalRequestIdForTest(v *messagekit.OpenApprovalRequest) string {
	return messagekit.OpenApprovalRequestIdForTest(v)
}

func OpenApprovalRequestWaitingOnForTest(v *messagekit.OpenApprovalRequest) string {
	return messagekit.OpenApprovalRequestWaitingOnForTest(v)
}
