//go:build testhooks

package documentkit

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const IssueArtifactsStatementForTest = IssueArtifactsStatement

var LatestArtifactVersionsStatementForTest = latestArtifactVersionsStatement

var ArtifactHeadsStatementForTest = artifactHeadsStatement

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
