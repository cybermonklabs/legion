package main

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHandoverEndsAtAForwardTheGrantRefuses(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-denied"
		holder = "ses_kept_handover_denied"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	var forwards atomic.Int32
	clk := clocktest.New(time.Now())
	cfg := harness.config
	cfg.clock = clk
	cfg.forwardRole = inlineForward(func(subject string, _ contracts.Envelope, _ string, _ time.Duration) error {
		forwards.Add(1)
		return fmt.Errorf("bus: %w to %q: nats: permissions violation", bus.ErrPublishDenied, subject)
	})

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		err := drainKeptRole(ctx, cfg, role, time.Now)
		ended <- err
	}()
	end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
	if end.paused {
		t.Fatalf("the handover whose forward the grant refuses armed its first pause of %s to walk the lane again after %d forwards (its clock held %v); want it ended at the refusal",
			roleKeepDrainRetryPause, forwards.Load(), end.armed)
	}
	if !errors.Is(end.err, bus.ErrPublishDenied) {
		t.Fatalf("the handover whose forward the grant refuses = %v, want the refusal carried out", end.err)
	}
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the handover forwarded %d times, want 1 forward and an end with no pause before another", got)
	}
}

func TestAHandoverEndsAtAWalkTheGrantRefusesWhileItsHolderReadFailed(t *testing.T) {
	t.Parallel()
	const (
		role   = "kept-handover-denied-unresolved"
		holder = "ses_kept_handover_denied_unresolved"
	)
	harness := newListenerDeliveryHarnessOn(t, deniedGrantClientWith(t, []bus.ConnectOption{
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))),
	}, bus.KeptRoleCursorSubject(role)))
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	claimRoleBeyondTheSessionCache(t, harness, holder, role)
	var reads atomic.Int32
	faultSessionReads(t, nil, harness.sessions, func(string) error {
		if reads.Add(1) == 1 {
			return errors.New("the session bucket's read did not answer")
		}
		return nil
	})

	clk := clocktest.New(time.Now())
	cfg := harness.config
	cfg.clock = clk
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pastItsHour := func() time.Time { return time.Now().Add(2 * roleKeepWindow) }
	ended := make(chan error, 1)
	go func() {
		err := drainKeptRole(ctx, cfg, role, pastItsHour)
		ended <- err
	}()

	end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
	if end.paused {
		t.Fatalf("the handover whose walk the grant refuses armed its first pause of %s to walk the lane again (its clock held %v); want it ended at the refusal:\n%s",
			roleKeepDrainRetryPause, end.armed, harness.logs.String())
	}
	if !errors.Is(end.err, bus.ErrPublishDenied) {
		t.Fatalf("the handover whose walk the grant refuses = %v, want the refusal carried out:\n%s", end.err, harness.logs.String())
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("the handover read the holder's session %d times, want 1: a second resolution is a second pass over a walk the grant refused", got)
	}
}
