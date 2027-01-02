//go:build testhooks

package sightkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentOwnerKeyForTest = agentOwnerKey

var ArtifactDeletedErrorForTest = ArtifactDeletedError

type ArtifactTargetForTest = ArtifactTarget

const IssueStatusReadForTest = issueStatusRead
