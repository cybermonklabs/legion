//go:build testhooks

package documents

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BoundedTransactionForTest = boundedTransaction

var CommitUnderBoundForTest = commitUnderBound

var LockRemovedDocumentForTest = lockRemovedDocument

type StoreAttributeReadForTest = storeAttributeRead

var CollectMyReviewsForTest = collectMyReviews
