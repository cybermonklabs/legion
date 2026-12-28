package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
