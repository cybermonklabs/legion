//go:build testhooks

package core

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskV2ForTest = AskV2

var AsksWaitingOnForTest = asksWaitingOn

type CommentWriteResponseForTest = CommentWriteResponse

type InboxDocumentForTest = inboxDocument

const LatestReviewsOrderForTest = latestReviewsOrder

const LatestReviewsSelectForTest = latestReviewsSelect
