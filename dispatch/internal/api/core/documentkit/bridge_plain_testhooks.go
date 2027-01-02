//go:build testhooks

package documentkit

// What the tests of plain alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AdviceAsksForTest = AdviceAsks

var ReadDocumentBlocksForTest = readDocumentBlocks

var SessionWriteTypesForTest = sessionWriteTypes

var SessionWritesSinceHumanQueryForTest = sessionWritesSinceHumanQuery
