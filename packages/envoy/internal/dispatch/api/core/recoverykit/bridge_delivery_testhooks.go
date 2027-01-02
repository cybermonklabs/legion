//go:build testhooks

package recoverykit

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func SweepCutoffAtForTest(v *SweepCutoff) time.Time { return v.At }

func SweepCutoffClockOfForTest(v SweepCutoff) clock.Clock { return v.Clock }

type SweepCutoffForTest = SweepCutoff

var SweepCutoffFromForTest = SweepCutoffFrom

type SweepCutoffKeyForTest = SweepCutoffKey
