//go:build testhooks

package checkkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewCheckStateCIForTest(f core.CheckStateCIFieldsForTest) *CheckStateCI {
	return &CheckStateCI{Ci: f.Ci, Result: f.Result}
}

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
