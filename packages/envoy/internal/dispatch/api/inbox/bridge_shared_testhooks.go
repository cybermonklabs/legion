//go:build testhooks

package inbox

import inboxops "github.com/sjawhar/envoy/dispatchops/inbox"

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const InboxDismissAgentPrefixForTest = inboxDismissAgentPrefix

const InboxDismissReplyPrefixForTest = inboxDismissReplyPrefix

const InboxReadLockThreadsForTest = inboxReadLockThreads

type MarkUpdatesV2ForTest = markUpdatesV2

type MeInboxForTest = inboxops.MeInbox

var MyAgentDismissedRowsQueryForTest = myAgentDismissedRowsQuery

var MyAgentPageQueryForTest = myAgentPageQuery

var MyRepliesCountQueryForTest = myRepliesCountQuery

const MyRepliesDismissedPageForTest = myRepliesDismissedPage

var MyRepliesDismissedPageQueryForTest = myRepliesDismissedPageQuery

var MyRepliesPageQueryForTest = myRepliesPageQuery

const MyRepliesStateInboxForTest = myRepliesStateInbox

const MyRepliesStateUnreadForTest = myRepliesStateUnread

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AsksWaitingCountForTest = AsksWaitingCount

type InboxAskForTest = inboxops.InboxAsk

type MarkV2ForTest = MarkV2

type UserAgentStateForTest = UserAgentState

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
