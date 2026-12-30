//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const CheckPerson = "a.person@d.example"

type EndedIssuer struct{}

func (EndedIssuer) Refresh(context.Context, string) (oidc.Session, error) {
	return oidc.Session{}, oidc.ErrGrantRefused
}

type CacheClock struct {
	*clocktest.Fake
	Reads *VerifierClock
}

func (c CacheClock) Now() time.Time { return c.Reads.Now() }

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

func BrokerAnswerHolds() time.Duration {
	return time.Duration(*LiveNamedTokenAt("", time.Time{}).ValidFor) * time.Second
}
func Ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
