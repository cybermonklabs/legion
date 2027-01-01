//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func NewFixedStartFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
}
