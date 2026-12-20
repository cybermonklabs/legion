package main

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// End to end: a forward's confirm that did not land, whose read back did not answer either, ends
// the walk unsettled (unsettledConfirm); the handover lets the guard go, reads the cursor again
// once the connection is back, and finds the write not stored, so the copy is not reported as
// delivered (settleConfirm); and the handover's next pass, once the claim is no longer outstanding
// (its clock two claim windows on), takes the claim over and ends the copy as a repeat its attempt
// record holds. The copy reaches the holder once and is counted once, as a repeat, and the cursor
// ends past it.
//
// The proxy holds the confirm back from the server once the walk has sent it
// (testnats.Proxy.Withhold), so it never lands, and then cuts the connection and refuses every
// reconnect: the write answers the loss, and the read back, made under the role's guard
// (bus.WithLockHeld), answers the loss at once. The row lets the connection back once the handover
// has let the guard go while it was down.
//
// The control is a settle that takes an unknown write as landed without reading it: the copy is
// then reported as forwarded beside the takeover's repeat, and the row fails at its count.
func TestAnUnknownConfirmIsSettledThenTakenOverAndCountedOnce(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, proxy.URL())
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	const (
		role   = "kept-settle-takeover"
		holder = "ses_kept_settle_takeover"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the role message; the listener log says why:\n%s", harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	var forwards atomic.Int32
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards.Add(1)
		return nil
	})
	// The confirm's whole body: the end write that finishes the same copy carries an end_id after
	// it, and the claim names the copy as claiming, so neither is held.
	confirm := proxy.Withhold(bus.KeptRoleCursorSubject(role), fmt.Sprintf(`{"kept":%d,"claiming":0}`, kept.sequence))
	later := func() time.Time { return time.Now().Add(2 * bus.KeptRoleClaimWindow) }

	ended := startDrain(testwait.Context(t), cfg, role, later)
	testwait.Receive(t, "the walk's confirm of the copy to reach the proxy, which holds it from the server", confirm.Held())
	proxy.Cut()
	t.Cleanup(proxy.Restore)
	requireGuardLetGoWhileDown(t, cfg.roleKeepDrains, client, role, ended)
	proxy.Restore()
	if err := testwait.Receive(t, "the handover to return", ended); err != nil {
		t.Fatalf("the handover answered %v; log:\n%s", err, harness.logs.String())
	}

	logs := harness.logs.String()
	delivered := len(linesIn(logs, "listener role forwarded", map[string]any{"role": role}))
	repeats := len(linesIn(logs, keptRoleRefusalLines.repeat, map[string]any{"role": role}))
	if n := forwards.Load(); n != 1 || delivered != 0 || repeats != 1 {
		t.Fatalf("the copy was forwarded %d times, reported delivered %d times and as a repeat %d times; want forwarded once and counted once, as the repeat:\n%s", n, delivered, repeats, logs)
	}
	stored, err := harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read the cursor: %v", err)
	}
	if stored.Cursor.Kept != kept.sequence || stored.Cursor.Claiming != 0 {
		t.Fatalf("the cursor stands at %+v, want past the copy at %d with nothing claimed", stored.Cursor, kept.sequence)
	}
}
