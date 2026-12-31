//go:build testhooks

package issues

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var FindWrittenNodeForTest = findWrittenNode

var PointerEndForTest = pointerEnd

var RefuseUncoveredCheckForTest = RefuseUncoveredCheck
