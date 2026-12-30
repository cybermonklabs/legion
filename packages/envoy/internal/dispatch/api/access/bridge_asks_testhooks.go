//go:build testhooks

package access

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var MyRepliesPageArgsForTest = myRepliesPageArgs

const ProjectPlansLimitMaxForTest = projectPlansLimitMax

var QueueMyReplyPageDetailsForTest = queueMyReplyPageDetails
