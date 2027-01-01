//go:build testhooks

package access

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BrokerCallsForTest = brokerCalls

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveAssignedForTest = sessionMoveAssigned

type SessionMoveConsumedForTest = sessionMoveConsumed

var TokenScopesForTest = tokenScopes

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BrokerUnconfiguredRefusalForTest = BrokerUnconfiguredRefusal

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ReplayedBrokerBodyForTest = replayedBrokerBody
