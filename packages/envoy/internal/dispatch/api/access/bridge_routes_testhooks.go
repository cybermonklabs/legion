//go:build testhooks

package access

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AsOfCallerRowForTest = AsOfCallerRow

var MarkPathIDHiddenForTest = markPathIDHidden

var MeOfForTest = MeOf
