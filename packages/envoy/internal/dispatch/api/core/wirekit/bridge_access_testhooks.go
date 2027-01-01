//go:build testhooks

package wirekit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type MountKeyForTest = MountKey

var ReplayedBodyForTest = ReplayedBody

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const StoredOwnRefusalForTest = StoredOwnRefusal
