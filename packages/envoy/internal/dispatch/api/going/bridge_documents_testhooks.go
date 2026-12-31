//go:build testhooks

package going

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var GoingItemTextQueryForTest = goingItemTextQuery
