//go:build testhooks

package platform

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MaxSourceMapReadsForTest = MaxSourceMapReads

const SourceMapReadWaitForTest = sourceMapReadWait

const SourceMapStoreReadTimeoutForTest = sourceMapStoreReadTimeout
