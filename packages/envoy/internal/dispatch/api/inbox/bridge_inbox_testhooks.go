//go:build testhooks

package inbox

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const InboxDismissAskPrefixForTest = inboxDismissAskPrefix

const InboxDismissLockAgentRootsForTest = inboxDismissLockAgentRoots

const InboxDismissLockAgentThreadsForTest = inboxDismissLockAgentThreads

type InboxDismissResponseForTest = inboxDismissResponse

type InboxReadResponseForTest = inboxReadResponse

var MyRepliesCursorOfForTest = myRepliesCursorOf

const MyRepliesStateDismissedForTest = myRepliesStateDismissed

const MyReplyKindReplyForTest = myReplyKindReply

type SessionAskCountForTest = sessionAskCount

var SessionAskCountsForTest = sessionAskCounts

type SessionAskCountsReadForTest = sessionAskCountsRead

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AsksWaitingOnForTest = asksWaitingOn
