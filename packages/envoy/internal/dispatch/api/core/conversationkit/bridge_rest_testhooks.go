//go:build testhooks

package conversationkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const BroadcastResolveTimeoutForTest = broadcastResolveTimeout

var CallsOfForTest = CallsOf

var CommentThreadPageQueryForTest = commentThreadPageQuery

var QueueOwnAgentReplyRootLockForTest = queueOwnAgentReplyRootLock

const ReplyChainQueryForTest = ReplyChainQuery

var ReviewerActorForTest = ReviewerActor

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
