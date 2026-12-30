//go:build testhooks

package access

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const InboxDismissAskPrefixForTest = inboxDismissAskPrefix

const InboxDismissLockAgentRootsForTest = inboxDismissLockAgentRoots

type InboxDismissResponseForTest = inboxDismissResponse

type InboxReadResponseForTest = inboxReadResponse

var MyRepliesCursorOfForTest = myRepliesCursorOf

const MyRepliesStateDismissedForTest = myRepliesStateDismissed

const MyReplyKindReplyForTest = myReplyKindReply

var SeenIssueStatementForTest = seenIssueStatement

type SessionAskCountForTest = sessionAskCount

var SessionAskCountsForTest = sessionAskCounts

type SessionAskCountsReadForTest = sessionAskCountsRead
