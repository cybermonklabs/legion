//go:build testhooks

package core

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BlockTextContentForTest = BlockTextContent

var HeldRequestKeyStateForTest = HeldRequestKey.State

var WithoutPrefixForTest = WithoutPrefix

var WriteAmbiguousIDForTest = writeAmbiguousID
