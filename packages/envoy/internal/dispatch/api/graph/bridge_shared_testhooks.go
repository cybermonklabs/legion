//go:build testhooks

package graph

import "github.com/sjawhar/envoy/internal/dispatch/refs"

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensFindingReadForTest = lensFindingRead

type LensReadForTest = lensRead

type NodeLensesForTest = nodeLenses

type ReferenceReadForTest = ReferenceRead

type ReferencesV2ForTest = referencesV2

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GraphReferencesReadForTest = GraphReferencesRead

const MarkdownRoundTripLimitForTest = MarkdownRoundTripLimit

type MarkdownRoundTripResponseForTest = MarkdownRoundTripResponse

type PersonNodeForTest = PersonNode

const PersonNodeTitleRunesForTest = refs.TitleRunesForTest

type PersonNodesForTest = PersonNodes

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const NearCopyCheckUnrecordedUnreadableForTest = NearCopyCheckUnrecordedUnreadable
