//go:build testhooks

package main

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheAskAtTheBackoffBoundaryReachesTheServerPastALateRefusalReport is the "active refusal keeps
// its original backoff" case of TestNoCallCleanupPreservesTheConsumerGrantAnswer with the order forced
// that made that case fail before #19015 gave it a retry (INFRA-10477): the client handles the report
// of an earlier refusal of the probe's subject on its shared connection only after the ask at the
// backoff boundary began, and before the ask's probe went out. That refusal is not the probe's, so the
// ask still sends its probe, and the server refuses it.
func TestTheAskAtTheBackoffBoundaryReachesTheServerPastALateRefusalReport(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	rig, now := grantCacheRig(t, listenerURL, dispatchURL)
	m := rig.deps.consumers
	if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds || !m.grantRefused() {
		t.Fatalf("the real refused probe did not establish a refusal episode: %t, %v", holds, err)
	}
	awaitRefusalsLogged(t, m.consumers)
	if refused := refusedProbes(server); refused != 1 {
		t.Fatalf("the server refused %d probes of the first ask, want one:\n%s", refused, server.Log())
	}

	deliver, err := m.consumers.HoldEarlierRefusalForTest(testwait.Context(t), "$JS.API.CONSUMER.LIST."+bus.Stream)
	if err != nil {
		t.Fatalf("hold an earlier refusal of the probe's subject: %v", err)
	}
	// A failed row still releases the held report, so the client's error handler does not stay blocked.
	t.Cleanup(func() { _ = deliver() })
	var deliveredFirst atomic.Bool
	restore := m.consumers.BeforePublishForTest(func() {
		if err := deliver(); err != nil {
			t.Errorf("deliver the earlier refusal as a publish begins: %v", err)
			return
		}
		deliveredFirst.CompareAndSwap(false, true)
	})
	defer restore()

	now.advance(noGrantBackoff)
	if m.grantRefused() {
		t.Fatal("the refusal episode did not end at its original backoff")
	}
	if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds {
		t.Fatalf("the refused user's answer at the original backoff boundary = %t, %v", holds, err)
	}
	if !deliveredFirst.Load() {
		t.Fatal("the ask at the backoff boundary returned before any of its publishes began, so the client never handled the earlier refusal first")
	}
	awaitRefusalsLogged(t, m.consumers)
	if refused := refusedProbes(server); refused != 3 {
		t.Fatalf("the server refused %d consumer lists, want 3: the first ask's probe, the test's earlier publish, and the probe of the ask at the backoff boundary, which the late report of the earlier refusal must not stop:\n%s",
			refused, server.Log())
	}
}
