package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKeptCopyItsDrainNeverForwardedStillReachesTheRolesHolder(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-claimed-then-lost"
		holder = "ses_kept_claimed_then_lost"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claimed-then-lost-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	key := roleForwardDedupePrefix + item.DedupeKey

	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	ctx := testwait.Context(t)
	claimRoleWith(t, harness, holder, role, entry)

	clk := clocktest.New(time.Now())
	lostCtx, cancelLost := context.WithCancel(ctx)
	defer cancelLost()
	lost := harness.config
	lost.clock = clk
	lost.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		return errors.New("this listener ended between its claim of the copy and its forward")
	})
	ended := startDrain(lostCtx, lost, role, time.Now)
	awaitHandoverPause(t, clk, roleKeepDrainRetryPause)
	cancelLost()
	if err := testwait.Receive(t, "the drain whose forward never completed to end", ended); err == nil {
		t.Fatalf("the drain whose forward never completed reported no error, so this test no longer reaches the moment it is about")
	}

	var handed []string
	replacement := harness.config
	replacement.roleKeepDrains = newRoleKeepGuards()
	replacement.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		handed = append(handed, forwarded.DedupeKey)
		return nil
	})
	if err := drainKeptRole(ctx, replacement, role, time.Now); err != nil {
		t.Fatalf("the replacement listener's drain of role %s's kept lane: %v", role, err)
	}
	if !slices.Contains(handed, key) {
		t.Fatalf("the kept copy under %s reached no holder after the drain that claimed it ended before forwarding it; the replacement drain handed over %v. A message answered 202 kept is never lost: the worst case is a duplicate the holder drops by its key", key, handed)
	}
}
