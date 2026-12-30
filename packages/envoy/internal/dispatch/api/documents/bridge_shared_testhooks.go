//go:build testhooks

package documents

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type BlockSchemaReadForTest = blockSchemaRead

var DocumentSubscriberBaseForTest = documentSubscriberBase

var ParsePremortemForTest = parsePremortem

var ParseSpecRootsForTest = parseSpecRoots

type SpecFormReadForTest = specFormRead

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

const UnguardedReplacementsMetricForTest = unguardedReplacementsMetric
