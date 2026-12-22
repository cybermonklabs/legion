package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A report a handover owes once the listener's stop has given up its wait for the handovers
// (roleKeepGuards.await, whose context ended first) is not run: the stop goes on to drain the role
// lane and then the main client the report publishes through, so a report started then races
// those drains. It is dropped with a warning that names the stop. Here a handover the stop waits
// for never returns, the stop's wait ends at a context already done, and a report owed afterwards
// on a guard of that set must not run by the time the handover has let the guard go.
//
// The control is keptRoleGuard.owe running every report it is owed whatever the stop did: the
// report runs, and the row fails at its check that it did not.
func TestAReportOwedAfterTheStopGaveUpItsWaitIsDropped(t *testing.T) {
	t.Parallel()
	guards := newRoleKeepGuards()
	stuck := make(chan struct{})
	if !guards.run(func(context.Context) { <-stuck }) {
		t.Fatal("the set admitted no handover before its stop")
	}
	t.Cleanup(func() { close(stuck) })
	ended, end := context.WithCancel(context.Background())
	end()
	if guards.await(ended) {
		t.Fatal("the stop's wait reported every handover returned while one still runs")
	}
	const role = "kept-stop-gave-up"
	logs := &cmdtest.LockedBuffer{}
	guard := newKeptRoleGuard(guards, role, logging.NewWithWriter("test", logs), true)
	var ran atomic.Bool
	guard.owe(func() { ran.Store(true) })
	guard.letGo()
	if ran.Load() {
		t.Fatal("a report owed after the stop gave up its wait ran, against the drains the stop makes next")
	}
	if lines := linesIn(logs.String(), "listener kept role report dropped: the listener's stop gave up its wait for the role's handover before the report ran", map[string]any{"role": role}); len(lines) != 1 {
		t.Fatalf("the dropped report was logged %d times naming role %s, want once; log:\n%s", len(lines), role, logs.String())
	}
}

// A kept role guard is built only with the listener's set of guards (newKeptRoleGuard): owe learns
// from that set alone that the stop gave up its wait, so a guard built without it would run every
// report it owes, the one TestAReportOwedAfterTheStopGaveUpItsWaitIsDropped drops among them.
//
// The control is a constructor that builds the guard with no set: it returns, and the row fails at
// its check that the build panicked.
func TestAKeptRoleGuardWithoutItsSetOfGuardsIsRefused(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("a kept role guard was built without its set of guards")
		}
	}()
	newKeptRoleGuard(nil, "kept-no-set", logging.New("test"), true)
}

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

// The keep sweep's handover of a role's lane (handOverSweptRole), whose walk's confirm of a
// forwarded copy the stream stored while the connection's loss took its acknowledgement, and whose
// read back found the connection down, settles that confirm once the connection is back with the
// guard let go (settleConfirm), takes the guard again and goes on to the lane's next copy in the
// same pass of the sweep: both copies are forwarded in order, each is reported once, and nothing
// is logged at ERROR.
//
// The hold withholds the acknowledgement of the walk's first cursor write after its first forward,
// the confirm, which the stream stores; the row then cuts the hold and refuses every reconnect, so
// the confirm answers the loss and its read back, made under the role's guard (bus.WithLockHeld),
// answers the loss at once, unsent. The row takes the guard while the connection is down, gives it
// back and restores the hold.
//
// The control is a pass that ends its handover once that settle has taken the guard again
// (keptLaneHandover.outlasts answering false): the sweep's handover ends with the first copy, and
// the row fails at its check that the second copy was forwarded.
func TestASweptHandoverWhoseConfirmCouldNotBeReadBackGoesOnToTheLanesNextCopy(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	const (
		role   = "kept-settle-sweep-goes-on"
		holder = "ses_kept_settle_sweep_goes_on"
	)
	first := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	second := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-2")
	for _, item := range []contracts.Envelope{first, second} {
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep %s; the listener log says why:\n%s", item.DedupeKey, harness.logs.String())
		}
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	var (
		mu        sync.Mutex
		forwarded []string
		holding   sync.Once
		held      *testnats.HeldReplies
		armed     = make(chan struct{})
	)
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		mu.Lock()
		forwarded = append(forwarded, item.DedupeKey)
		mu.Unlock()
		holding.Do(func() {
			held = hold.Hold(bus.KeptRoleCursorSubject(role))
			close(armed)
		})
		return nil
	})

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		sweepOnce(testwait.Context(t), cfg)
	}()
	testwait.Receive(t, "the walk's first forward", armed)
	testwait.Receive(t, "the hold to withhold the acknowledgement of the walk's confirm", held.Withheld())
	hold.Cut()
	t.Cleanup(hold.Restore)
	requireGuardLetGoWhileDown(t, cfg.roleKeepDrains, client, role, ended)
	hold.Restore()
	testwait.Receive(t, "the sweep's pass to end", ended)

	mu.Lock()
	got := append([]string(nil), forwarded...)
	mu.Unlock()
	logs := harness.logs.String()
	if len(got) != 2 || !strings.HasSuffix(got[0], first.DedupeKey) || !strings.HasSuffix(got[1], second.DedupeKey) {
		t.Fatalf("the sweep's pass forwarded %v, want the first copy and then the second; log:\n%s", got, logs)
	}
	if n := len(linesIn(logs, "listener role forwarded", map[string]any{"role": role})); n != 2 {
		t.Fatalf("the sweep's pass reported %d forwards, want each copy once; log:\n%s", n, logs)
	}
	if strings.Contains(logs, `"level":"ERROR"`) {
		t.Fatalf("the sweep's pass logged at ERROR:\n%s", logs)
	}
}
