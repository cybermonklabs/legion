//go:build testhooks

package platform

import (
	"time"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewSlowWriteArmForTest(f SlowWriteArmFieldsForTest) *slowWriteArm {
	return &slowWriteArm{delay: f.Delay, released: f.Released}
}

type SlowWriteArmFieldsForTest struct {
	Delay    time.Duration
	Released chan struct{}
}
