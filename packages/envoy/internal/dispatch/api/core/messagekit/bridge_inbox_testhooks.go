//go:build testhooks

package messagekit

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CommentWriteResponseForTest = CommentWriteResponse

const LatestReviewsOrderForTest = latestReviewsOrder

const LatestReviewsSelectForTest = latestReviewsSelect
