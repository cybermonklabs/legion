package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// noticeAckWindow sets the notice rows' automatic redelivery hang guard to the test binary's
// remaining deadline plus one hour, or 365 days when unbounded. It is computed once per rig and
// set through configureRelay before ownership or any consumer create or update, so every
// registration and RestartAtFloor uses the same window. Receipt, pause and retry deadlines stay
// on the relay's fake clock; an explicit NakWithDelay still runs on the server's clock.
//
// With Go 1.27.3, NATS 2.15.1 and GOMAXPROCS=2, the six notice roots ran 20 times under
// -race -parallel=16 in 41.788 s for the whole package, including its completion fences and
// cleanup. That whole run bounds each counted interval. Even the conservative 1 h window floor
// leaves more than 3558 s of margin; all 900 server readbacks were above 4160 s.
type noticeAckWindow time.Duration

func newNoticeAckWindow(t *testing.T) noticeAckWindow {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return noticeAckWindow(365 * 24 * time.Hour)
	}
	return noticeAckWindow(time.Until(deadline) + time.Hour)
}

func (window noticeAckWindow) configure(relays *sessionRelays) {
	relays.delivery.consumers.SetAckWait(time.Duration(window))
}

// require reads the actual server configuration, including after a consumer restart, rather
// than inferring it from the fixture. A lost window fails the row's exact-count precondition.
func (window noticeAckWindow) require(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the notice count window of %s: %v", sessionID, err)
	}
	t.Logf("notice count window for %s (consumer %s): server AckWait %s", sessionID, info.Name, info.Config.AckWait)
	if info.Config.AckWait != time.Duration(window) {
		t.Fatalf("UNKNOWN: the consumer of %s has AckWait %s, want the notice count window %s configured before its creation", sessionID, info.Config.AckWait, time.Duration(window))
	}
}
