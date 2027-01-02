//go:build testhooks

package inbox

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerReplyForTest = answerReply

var InboxReadReplyThreadsForTest = inboxReadReplyThreads

var InboxRestoreAgentThreadsForTest = inboxRestoreAgentThreads

var InboxRestoreReplyThreadsForTest = inboxRestoreReplyThreads

var HeldMyAgentPageQueryForTest = heldMyAgentPageQuery

var MyAgentCountedInboxRowsQueryForTest = myAgentCountedInboxRowsQuery

var MyAgentDismissedForwardQueryForTest = myAgentDismissedForwardQuery

var MyAgentDismissedFromQueryForTest = myAgentDismissedFromQuery

var MyAgentInboxRowsQueryForTest = myAgentInboxRowsQuery

type MyRepliesCursorFieldsForTest struct {
	At     string
	Thread string
}

var MyRepliesDismissedForwardQueryForTest = myRepliesDismissedForwardQuery

var MyRepliesDismissedFromQueryForTest = myRepliesDismissedFromQuery

var MyRepliesInboxCountQueryForTest = myRepliesInboxCountQuery

var MyRepliesInboxPageQueryForTest = myRepliesInboxPageQuery

type MyThreadsV2ForTest = myThreadsV2

func NewMyRepliesCursorForTest(f MyRepliesCursorFieldsForTest) *myRepliesCursor {
	return &myRepliesCursor{at: f.At, thread: f.Thread}
}

var ScanMyReplyAnswerForTest = scanMyReplyAnswer

var SeenMessageMarksQueryForTest = pagedMarksOf["message"].pageOfSeen(pagedMarksOf["message"].list("$4"), "$4")

var ScanMyReplyRowForTest = scanMyReplyRow

var UnreadDirectRepliesArgsForTest = unreadDirectRepliesArgs

var WithAfterForTest = withAfter

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var UserAgentStatesQueryForTest = everyAgentState
