//go:build testhooks

package api

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskV2ForTest = askV2

var AsksWaitingOnForTest = asksWaitingOn

type CommentWriteResponseForTest = commentWriteResponse

const InboxDismissAskPrefixForTest = inboxDismissAskPrefix

const InboxDismissLockAgentRootsForTest = inboxDismissLockAgentRoots

type InboxDismissResponseForTest = inboxDismissResponse

type InboxDocumentForTest = inboxDocument

type InboxReadResponseForTest = inboxReadResponse

const LatestReviewsOrderForTest = latestReviewsOrder

const LatestReviewsSelectForTest = latestReviewsSelect

var MisplacedIssueTargetsForTest = misplacedIssueTargets

var MyRepliesCursorOfForTest = myRepliesCursorOf

const MyRepliesStateDismissedForTest = myRepliesStateDismissed

const MyReplyKindReplyForTest = myReplyKindReply

var SeenIssueStatementForTest = seenIssueStatement

var ServerAddRecordedWriteRecipientsForTest = (*server).addRecordedWriteRecipients

type SessionAskCountForTest = sessionAskCount

var SessionAskCountsForTest = sessionAskCounts

type SessionAskCountsReadForTest = sessionAskCountsRead

var V2AskIDsForTest = v2AskIDs
