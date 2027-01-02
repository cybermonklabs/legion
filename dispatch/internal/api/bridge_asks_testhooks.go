//go:build testhooks

package api

import ()

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerProjectEventRelationshipsForTest = (*server).ProjectEventRelationships
