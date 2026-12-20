package main

// relay_socket_join_test.go holds the cleanup join of the relay socket rows' workers.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// joinWorker waits for done, which a worker closes as it returns. A passing test waits on the
// shared give-up, as its body's waits do. A test that has already failed waits at most
// testwait.CleanupShare, so a worker its failure left stuck is reported rather than waited for
// until the binary's deadline.
func joinWorker(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	if !t.Failed() {
		testwait.Receive(t, what, done)
		return
	}
	select {
	case <-done:
	case <-time.After(testwait.CleanupShare):
		select {
		case <-done:
		default:
			t.Errorf("gave up waiting for %s within %s, once the test had failed", what, testwait.CleanupShare)
		}
	}
}
