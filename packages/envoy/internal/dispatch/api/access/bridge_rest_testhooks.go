//go:build testhooks

package access

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ConversationVisibilityForTest = conversationVisibility

type CreatedProjectForTest = createdProject

var LockInboxAgentRootsForTest = lockInboxAgentRoots

var LockInboxAgentThreadsForTest = lockInboxAgentThreads

var LockInboxThreadsForTest = lockInboxThreads

var LockSessionMovesForTest = lockSessionMoves

var LockWithdrawnMessagesForTest = lockWithdrawnMessages

var PushWaitingIDsForTest = pushWaitingIDs

var MyAnswerItemColumnsForTest = myAnswerItemColumns

var ParseHistoryFiltersForTest = parseHistoryFilters
