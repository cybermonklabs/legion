//go:build testhooks

package wirekit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type EditLostErrorForTest = EditLostError

const KeyAnsweredForTest = KeyAnswered

const KeyedBodyMaxForTest = KeyedBodyMax

const MaxArtifactBlobSizeForTest = MaxArtifactBlobSize
