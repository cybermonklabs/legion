//go:build testhooks

package api

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const InboxDismissAskPrefixForTest = inboxDismissAskPrefix

const InboxDismissLockAgentRootsForTest = inboxDismissLockAgentRoots

type InboxDismissResponseForTest = inboxDismissResponse

type InboxReadResponseForTest = inboxReadResponse

var MisplacedIssueTargetsForTest = misplacedIssueTargets

var UnstatedKeptAnswersForTest = unstatedKeptAnswers

var MyRepliesCursorOfForTest = myRepliesCursorOf

const MyRepliesStateDismissedForTest = myRepliesStateDismissed

const MyReplyKindReplyForTest = myReplyKindReply

var SeenIssueStatementForTest = seenIssueStatement

var ServerAddRecordedWriteRecipientsForTest = (*server).AddRecordedWriteRecipients

type SessionAskCountForTest = sessionAskCount

var SessionAskCountsForTest = sessionAskCounts

type SessionAskCountsReadForTest = sessionAskCountsRead

var V2AskIDsForTest = v2AskIDs
