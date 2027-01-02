//go:build testhooks

package documents

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ArtifactReferenceV2ForTest = artifactReferenceV2

type StoredVersionAnswerForTest = storedVersionAnswer

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AttachmentDispositionForTest = attachmentDisposition

type DocumentSummaryForTest = DocumentSummary

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
