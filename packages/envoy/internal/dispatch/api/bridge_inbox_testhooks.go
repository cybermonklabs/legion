//go:build testhooks

package api

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const InboxDismissAskPrefixForTest = inboxDismissAskPrefix

const InboxDismissLockAgentRootsForTest = inboxDismissLockAgentRoots

const InboxDismissLockAgentThreadsForTest = inboxDismissLockAgentThreads

type InboxDismissResponseForTest = inboxDismissResponse

type InboxReadResponseForTest = inboxReadResponse

func InboxReadThreadsAgentRootsForTest(v *inboxReadThreads) []string { return v.agentRoots }

type InboxReadThreadsFieldsForTest struct {
	AgentRoots   []string
	DrawnUnread  []string
	Replies      []string
	RootSessions map[string]string
	RootVersions map[string]string
	Roots        map[string]string
	Sessions     []string
}

var InboxReadThreadsForOneTryForTest = inboxReadThreads.forOneTry

type InboxReadThreadsForTest = inboxReadThreads

var InboxReadThreadsKeepAgentRootsForTest = (*inboxReadThreads).keepAgentRoots

func InboxReadThreadsRepliesForTest(v *inboxReadThreads) []string { return v.replies }

var MisplacedIssueTargetsForTest = misplacedIssueTargets

var MyRepliesCursorOfForTest = myRepliesCursorOf

const MyRepliesStateDismissedForTest = myRepliesStateDismissed

const MyReplyKindReplyForTest = myReplyKindReply

func NewInboxReadThreadsForTest(f InboxReadThreadsFieldsForTest) *inboxReadThreads {
	return &inboxReadThreads{
		agentRoots: f.AgentRoots, drawnUnread: f.DrawnUnread, replies: f.Replies, rootSessions: f.RootSessions,
		rootVersions: f.RootVersions, roots: f.Roots, sessions: f.Sessions,
	}
}

var SeenIssueStatementForTest = seenIssueStatement

var ServerAddRecordedWriteRecipientsForTest = (*server).AddRecordedWriteRecipients

type SessionAskCountForTest = sessionAskCount

var SessionAskCountsForTest = sessionAskCounts

type SessionAskCountsReadForTest = sessionAskCountsRead

var V2AskIDsForTest = v2AskIDs
