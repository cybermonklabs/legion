package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func untilGiveUp(t testing.TB) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return time.Duration(1 << 60)
	}
	left := end.Sub(testwait.Now())
	if left <= 0 {
		t.Fatalf("the test's give-up (%s) has already passed: no request wait left", end.Format(time.RFC3339Nano))
	}
	return left
}

func answeredRequests(t testing.TB) bus.ConnectOption {
	return bus.WithRequestWait(untilGiveUp(t))
}

func startGuardAtGiveUp(t testing.TB) bus.ConnectOption {
	return bus.WithStartHangGuard(untilGiveUp(t))
}
