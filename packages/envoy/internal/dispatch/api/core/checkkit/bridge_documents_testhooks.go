//go:build testhooks

package checkkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ApprovedCheckHistorySQLForTest = ApprovedCheckHistorySQL

var FallbackMarkedVersionsSQLForTest = fallbackMarkedVersionsSQL
