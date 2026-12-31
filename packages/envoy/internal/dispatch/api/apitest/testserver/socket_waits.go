//go:build testhooks

package testserver

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func CheckedThrough(t *testing.T, served *api.ServerForTest, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		checked := api.ServerHeartbeatChecksForTest(served).Load()
		moved := at
		apitest.AwaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
		fake.Set(at)
		at = at.Add(every)
		apitest.AwaitArmedAt(t, fake, "a socket's check after the one the row moved to", at)
		ChecksReturn(t, served, fmt.Sprintf("the %d sockets' checks at %s, and the project reads they started, to return", sockets, moved.Format(time.RFC3339Nano)), checked, sockets, nil)
	}
	return at
}

func ChecksReturn(t *testing.T, served *api.ServerForTest, what string, checked int64, sockets int, ended func() bool) {
	t.Helper()
	apitest.WaitUntil(t, what, func() bool {
		if ended != nil && ended() {
			return true
		}
		answered := api.ServerRoomReadsAnsweredForTest(served).Load()
		return api.ServerHeartbeatChecksForTest(served).Load() >= checked+int64(sockets) && answered >= api.ServerRoomReadsStartedForTest(served).Load()
	})
}

func ChecksReturnAlone(t *testing.T, served *api.ServerForTest, what string, checked int64, n int) {
	t.Helper()
	apitest.WaitUntil(t, what, func() bool {
		return api.ServerHeartbeatChecksForTest(served).Load() >= checked+int64(n)
	})
}

func SocketChecksResolve(t *testing.T, served *api.ServerForTest, fake *clocktest.Fake, reads *apitest.VerifierClock, first, next time.Time, check time.Duration, open func() (bool, string), what string) {
	t.Helper()
	closed := func() bool {
		if open == nil {
			return false
		}
		isOpen, _ := open()
		return !isOpen
	}
	detail := func() string {
		if open == nil {
			return ""
		}
		_, how := open()
		if how == "" {
			return ""
		}
		return " (" + how + ")"
	}
	for at := first; ; at = at.Add(check) {
		armed := testwait.Until(t, what+": its check armed for "+at.Format(time.RFC3339Nano)+", or its end (the deadlines armed)", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, closed() || slices.ContainsFunc(armed, at.Equal)
		})
		if closed() {
			t.Fatalf("%s ended%s with its check at %s not yet taken (deadlines armed: %v), want it open: an earlier check refused its caller", what, detail(), at.Format(time.RFC3339Nano), armed)
		}
		if !at.Before(next) {
			return
		}
		checked := api.ServerHeartbeatChecksForTest(served).Load()
		var before int64
		if reads != nil {
			before = reads.Reads.Load()
		}
		fake.Set(at)
		ChecksReturn(t, served, fmt.Sprintf("%s: its check at %s, and the project reads it started, to return, or its end", what, at.Format(time.RFC3339Nano)), checked, 1, closed)
		if api.ServerHeartbeatChecksForTest(served).Load() == checked {
			t.Fatalf("%s ended%s with its check at %s not yet taken, want it open: an earlier check refused its caller", what, detail(), at.Format(time.RFC3339Nano))
		}
		if reads != nil {
			apitest.WaitUntil(t, fmt.Sprintf("%s: its check at %s to read its caller's entry, or its end", what, at.Format(time.RFC3339Nano)), func() bool {
				return closed() || reads.Reads.Load() > before
			})
		}
	}
}

// DriveHeartbeats advances each tick after the sockets have armed it and waits for their checks to finish.
func DriveHeartbeats(t testing.TB, served *api.ServerForTest, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		apitest.AwaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
		checked := api.ServerHeartbeatChecksForTest(served).Load() + int64(sockets)
		fake.Set(at)
		testwait.Until(t, fmt.Sprintf("heartbeat %s to finish %d total checks", at.Format(time.RFC3339Nano), checked), func() (int64, bool) {
			completed := api.ServerHeartbeatChecksForTest(served).Load()
			return completed, completed >= checked
		})
		at = at.Add(every)
	}
	apitest.AwaitArmedCountAt(t, fake, "the sockets' next check", at, sockets)
	return at
}

// ResolvedThrough verifies that each driven heartbeat resolved the caller once.
func ResolvedThrough(t testing.TB, served *api.ServerForTest, fake *clocktest.Fake, first time.Time, n int, every time.Duration, logins *apitest.CountedLogins) time.Time {
	t.Helper()
	looked := logins.Looked.Load()
	_, beforeRefusals := logins.LookupCounts()
	next := DriveHeartbeats(t, served, fake, first, n, every, 1)
	returned, refused := logins.LookupCounts()
	if calls := returned - looked; calls != int64(n) {
		t.Fatalf("%d caller lookups returned for %d heartbeats, want one per heartbeat", calls, n)
	}
	if refusals := refused - beforeRefusals; refusals != 0 {
		t.Fatalf("%d of the lookups by the %d checks the row moved through refused the socket's caller, want none: the caller has not ended", refusals, n)
	}
	return next
}

func LiveSocketOpen(client *SocketClient) func() (bool, string) {
	return func() (bool, string) {
		if client.Open() {
			return true, ""
		}
		return false, fmt.Sprint(client.Err)
	}
}
