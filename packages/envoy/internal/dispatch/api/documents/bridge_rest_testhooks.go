//go:build testhooks

package documents

var BoundedCommitErrorForTest = boundedCommitError

var CommitUnderBoundForTest = commitUnderBound

var LockRemovedDocumentForTest = lockRemovedDocument

var CollectMyReviewsForTest = collectMyReviews

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var V2UploadForTest = v2Upload

var ArtifactKindForTest = artifactKind
