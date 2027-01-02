//go:build testhooks

package answerkit

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var EncodeJSONForTest = EncodeJSON
