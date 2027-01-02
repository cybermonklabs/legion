//go:build testhooks

package results

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckBlockRefForTest = CheckBlockRef

type CheckResultRecordedForTest = checkResultRecorded

var IndexedCheckBlockForTest = indexedCheckBlock
