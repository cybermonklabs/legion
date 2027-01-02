//go:build testhooks

package conversationkit

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CommentPartiesOfForTest = commentPartiesOf

var CommentStoreWriteRowNodeForTest = CommentStoreWrite.RowNode

var NewCommentListForTest = newCommentList

const OwnAgentReplyLockRootForTest = ownAgentReplyLockRoot

var ReadOwnerCommentsAmongForTest = readOwnerCommentsAmong

const RegisteredAfterAllowanceForTest = registeredAfterAllowance

type SubscriberForTest = Subscriber
