//go:build testhooks

package access

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const RelatedExcludeLimitForTest = relatedExcludeLimit
