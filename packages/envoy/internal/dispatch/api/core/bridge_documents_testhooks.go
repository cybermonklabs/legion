//go:build testhooks

package core

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentOwnerKeyForTest = agentOwnerKey

var ApiRouteKeyedForTest = ApiRoute.Keyed

var ArtifactDeletedErrorForTest = ArtifactDeletedError

type ArtifactTargetForTest = ArtifactTarget

var BlockTextContentForTest = BlockTextContent

type EditLostErrorForTest = EditLostError

var HeldRequestKeyStateForTest = HeldRequestKey.State

const IssueStatusReadForTest = issueStatusRead

const KeyAnsweredForTest = KeyAnswered

const KeyedBodyMaxForTest = KeyedBodyMax

const MaxArtifactBlobSizeForTest = MaxArtifactBlobSize

var WithoutPrefixForTest = WithoutPrefix

var WriteAmbiguousIDForTest = writeAmbiguousID
