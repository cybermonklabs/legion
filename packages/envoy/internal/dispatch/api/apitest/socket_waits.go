//go:build testhooks

package apitest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func DriveHeartbeats(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		AwaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
		fake.Set(at)
		at = at.Add(every)
	}
	AwaitArmedCountAt(t, fake, "the sockets' check after the ones the row moved through", at, sockets)
	return at
}
