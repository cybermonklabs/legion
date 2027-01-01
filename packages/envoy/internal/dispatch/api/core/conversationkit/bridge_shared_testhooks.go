//go:build testhooks

package conversationkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CommentReadForTest = CommentRead

const CommentRowQueryForTest = CommentRowQuery

func CommentStoreWriteWrittenForTest(v *CommentStoreWrite) graphstore.Uncaused { return v.Written }

var CommentStoredForTest = CommentStored

var FailedAttemptTimesSQLForTest = failedAttemptTimesSQL

var IntervalOfForTest = IntervalOf

const MessageDeliveryColumnsForTest = MessageDeliveryColumns

const RelayOutcomeBoundForTest = relayOutcomeBound

type ReviewerCallForTest = ReviewerCall

var ScanCommentDeliveryForTest = ScanCommentDelivery

var ScanMessageDeliveryForTest = ScanMessageDelivery

var ScopedCommentSideTablesQueryForTest = scopedCommentSideTablesQuery

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
