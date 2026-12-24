package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A walk whose window (roleKeepDrainWindow) ends inside the confirm of the copy it forwarded leaves
// that confirm unknown: the write waits for its answer until the window ends, and its read back
// runs under the ended window, so confirm answers the write's own error and the walk's claim of the
// copy stands (roleKeepLaneCursor.confirm). The handover waits out the failed walk and walks again;
// that walk finds the claim as old as the walk's window, which is the claim's own
// (bus.KeptRoleClaimWindow), takes it over, and walks the rest of the lane. Three copies are kept
// for a live holder; the proxy holds the first copy's confirm from the server
// (testnats.Proxy.Withhold), so the write never lands and its answer never comes. The walk's window
// (drainWindowClock) and its reading of the claim's age run on a clock the row moves once the proxy
// holds the confirm: to the window's end, and to the claim's age of one window where that is later.
// Every copy must be forwarded, the lane drained, and nothing logged at ERROR. Each wait ends only
// at the test's deadline.
//
// The control is keptLaneHandover.pass ending the handover on a walk that failed: the handover
// returns the unconfirmed copy's failure with one forward and the other copies left on the lane,
// and the row fails at its check of the forwarded copies.
func TestAWalkWhoseWindowEndsInsideAConfirmGoesOnToTheRestOfTheLane(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	cfg := harness.config
	const (
		role   = "kept-window-ends-in-confirm"
		holder = "ses_kept_window_ends_in_confirm"
	)
	var (
		items []contracts.Envelope
		kept  []keptRoleCopy
	)
	for _, n := range []string{"-1", "-2", "-3"} {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+n)
		copied, err := keepRoleMessage(cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatalf("keep %s; the listener log says why:\n%s", item.DedupeKey, harness.logs.String())
		}
		items = append(items, item)
		kept = append(kept, copied)
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	// The confirm's whole body: the end write that finishes the same copy carries an end_id after
	// it, and the claim names the copy as claiming, so neither is held.
	confirm := proxy.Withhold(bus.KeptRoleCursorSubject(role), fmt.Sprintf(`{"kept":%d,"claiming":0}`, kept[0].sequence))
	var (
		mu        sync.Mutex
		forwarded []string
	)
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		forwarded = append(forwarded, item.DedupeKey)
		return nil
	})

	walk := clocktest.New(time.Now())
	cfg.drainWindowClock = walk
	windowEnd := walk.Now().Add(roleKeepDrainWindow)
	ended := startDrain(testwait.Context(t), cfg, role, walk.Now)
	testwait.Receive(t, "the walk's confirm of the first copy to reach the proxy, which holds it from the server", confirm.Held())
	if armed := walk.Armed(); !slices.Contains(armed, windowEnd) {
		t.Fatalf("the walk clock has the deadlines %v armed, want the walk's window at %s", armed, windowEnd)
	}
	ctx := testwait.Context(t)
	claimed, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil || claimed.Cursor.Claiming != kept[0].sequence {
		t.Fatalf("the cursor while the proxy holds the confirm stands at %+v (%v), want the walk's claim of the first copy %d", claimed.Cursor, err, kept[0].sequence)
	}
	aged := claimed.Written.Add(bus.KeptRoleClaimWindow)
	if aged.Before(windowEnd) {
		aged = windowEnd
	}
	walk.Set(aged)
	err = testwait.Receive(t, "the handover to return", ended)

	mu.Lock()
	got := append([]string(nil), forwarded...)
	mu.Unlock()
	for _, item := range items {
		found := false
		for _, key := range got {
			found = found || strings.HasSuffix(key, item.DedupeKey)
		}
		if !found {
			t.Fatalf("the handover forwarded %v, which lacks %s; want every copy forwarded (handover: %v); log:\n%s", got, item.DedupeKey, err, harness.logs.String())
		}
	}
	if err != nil {
		t.Fatalf("the handover answered %v; log:\n%s", err, harness.logs.String())
	}
	stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read the cursor: %v", err)
	}
	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatalf("read the lane's head: %v", err)
	}
	if stored.Cursor.Claiming != 0 || stored.Cursor.Kept != head.last {
		t.Fatalf("the cursor stands at %+v, want past the lane's last copy %d with nothing claimed", stored.Cursor, head.last)
	}
	if logs := harness.logs.String(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Fatalf("the handover logged at ERROR:\n%s", logs)
	}
}
