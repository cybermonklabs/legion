//go:build testhooks

package checkkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const CheckWhenAfterMergeForTest = CheckWhenAfterMerge

const CheckWhenDefaultBranchForTest = CheckWhenDefaultBranch

func HeadCIRecordsReadErrForTest(v *HeadCIRecords) error { return v.ReadErr }

var ReadHeadCIRecordsForTest = ReadHeadCIRecords

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
