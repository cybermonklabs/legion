//go:build testhooks

package graph

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensFindingReadForTest = lensFindingRead

type LensReadForTest = lensRead

type NodeLensesForTest = nodeLenses

type ReferenceReadForTest = ReferenceRead

type ReferencesV2ForTest = referencesV2
