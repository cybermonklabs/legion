//go:build testhooks

package delivery

import (
	"context"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStatesSettlerRunFuncForTest(v *checkStatesSettler) func(ctx context.Context, wake <-chan struct{}) {
	return v.run
}
