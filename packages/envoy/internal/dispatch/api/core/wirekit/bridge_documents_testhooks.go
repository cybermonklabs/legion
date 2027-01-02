//go:build testhooks

package wirekit

import "github.com/sjawhar/envoy/internal/dispatch/displaymodel"

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type EditLostErrorForTest = displaymodel.EditLostError

const KeyAnsweredForTest = KeyAnswered

const KeyedBodyMaxForTest = KeyedBodyMax

const MaxArtifactBlobSizeForTest = MaxArtifactBlobSize
