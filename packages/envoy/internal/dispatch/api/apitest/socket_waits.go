//go:build testhooks

package apitest

import (
	"fmt"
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

func SocketClosesAtNext(t *testing.T, reads *VerifierClock, next time.Time, what string, open func() (bool, string)) {
	t.Helper()
	AwaitArmedAt(t, reads.Fake, "the check of "+what+" at its entry's end", next)
	release := reads.Hold(t, next)
	before := reads.Reads.Load()
	reads.Fake.Set(next)
	at := next.Format(time.RFC3339Nano)
	testwait.Until(t, fmt.Sprintf("the check of %s at %s to read the held clock, or the socket's end", what, at), func() (int64, bool) {
		read := reads.Reads.Load()
		isOpen, _ := open()
		return read, !isOpen || read > before
	})
	if isOpen, how := open(); !isOpen {
		t.Fatalf("%s ended (%s) before its check at %s read the held clock, want it open until that check: an earlier check closed it", what, how, at)
	}
	release()
}

func DocumentSocketOpen(peer *SyncedPeer) func() (bool, string) {
	connection := peer.Connection()
	return func() (bool, string) {
		if !Ended(connection.Ended) {
			return true, ""
		}
		return false, fmt.Sprintf("close frame %d", connection.CloseFrame())
	}
}
