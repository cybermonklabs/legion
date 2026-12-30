//go:build testhooks

package apitest

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const DocumentSocketTestWait = 10 * time.Second

func AwaitDocumentSocketHeartbeat(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.WithinPolling(t, DocumentSocketTestWait, testwait.Poll, what+" armed for "+at.Format(time.RFC3339Nano), func() bool {
		return slices.ContainsFunc(fake.Armed(), at.Equal)
	})
}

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
