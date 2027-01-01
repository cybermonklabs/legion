package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func joinWorker(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	if !t.Failed() {
		testwait.Receive(t, what, done)
		return
	}
	select {
	case <-done:
	case <-time.After(testwait.CleanupShare()):
		select {
		case <-done:
		default:
			t.Errorf("gave up waiting for %s within %s, once the test had failed", what, testwait.CleanupShare())
		}
	}
}
