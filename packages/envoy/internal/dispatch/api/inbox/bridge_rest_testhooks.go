//go:build testhooks

package inbox

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var LockInboxAgentRootsForTest = lockInboxAgentRoots

var LockInboxAgentThreadsForTest = lockInboxAgentThreads

var LockInboxThreadsForTest = lockInboxThreads

var MarkedAgentStatesForTest = markedAgentStates

var AgentStatesSQLForTest = []string{everyAgentState, markedAgentStates, seenAgentStates}
