//go:build testhooks

package platform

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RequestKeyMalformedRefusalForTest = requestKeyMalformedRefusal

var SweepRequestKeysForTest = SweepRequestKeys
