//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// prTitle is the title hubPR gives pull request number, as a frame's JSON carries it.
func prTitle(number int) string { return strconv.Quote("feat: change " + strconv.Itoa(number)) }

// requireNamesNoStalePR fails t when frame, which what names, names one of the pull requests stale,
// which the reset emptied: a frame of the generation the reset ended.
func requireNamesNoStalePR(t *testing.T, frame any, what string, stale []int) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	for _, number := range stale {
		if strings.Contains(string(raw), prTitle(number)) {
			t.Fatalf("%s names pull request #%d, which the reset emptied: %.400s", what, number, raw)
		}
	}
}

// nextDeltaNaming reads conn's frames until a delta of sub naming pull request number, and answers
// it with held, the body sub holds once every delta before it has been applied to the held body
// given (applyLiveDelta), kind being the view's: a freshness verdict, and a delta that does not
// name number (a recompute whose window alone moved, say), are let through, and with held nil
// no delta is applied. Any other frame, and a frame naming one of stale, fails t.
func nextDeltaNaming(t *testing.T, conn *fakeLiveConn, sub, kind string, held json.RawMessage, number int, stale ...int) (json.RawMessage, DeliveryLiveDelta) {
	t.Helper()
	for {
		frame := conn.next(t, "a delta of "+sub+" naming pull request #"+strconv.Itoa(number))
		requireNamesNoStalePR(t, frame, "a frame of "+sub, stale)
		switch sent := frame.(type) {
		case DeliveryLiveFreshness:
		case DeliveryLiveDelta:
			if sent.Sub != sub {
				t.Fatalf("a delta of %s, want one of %s", sent.Sub, sub)
			}
			raw, _ := json.Marshal(sent)
			if strings.Contains(string(raw), prTitle(number)) {
				return held, sent
			}
			if held != nil {
				held = applyLiveDelta(t, kind, held, sent)
			}
		default:
			raw, _ := json.Marshal(frame)
			t.Fatalf("frame = %.400s, want a delta of %s naming pull request #%d", raw, sub, number)
		}
	}
}

// awaitSnapshotOnceConfigured reads conn's frames after a reset until sub's snapshot, which must
// be the body the GET route answers for its window: the only frame allowed before it is the
// DELIVERY_NOT_CONFIGURED refusal of the emptied settings, and no frame may name one of stale.
func awaitSnapshotOnceConfigured(t *testing.T, conn *fakeLiveConn, sub string, handler http.Handler, stale ...int) DeliveryLiveSnapshot {
	t.Helper()
	for {
		frame := conn.next(t, "the snapshot of "+sub+" once delivery is configured again")
		requireNamesNoStalePR(t, frame, "a frame of "+sub+" after the reset", stale)
		switch sent := frame.(type) {
		case LiveError:
			if sent.Sub != sub || sent.Code != "DELIVERY_NOT_CONFIGURED" {
				t.Fatalf("refusal = %+v, want DELIVERY_NOT_CONFIGURED for %s", sent, sub)
			}
		case DeliveryLiveSnapshot:
			if sent.Sub != sub {
				t.Fatalf("a snapshot of %s, want one of %s", sent.Sub, sub)
			}
			requireSameBody(t, "the snapshot after the reset", sent.Body, getBody(t, handler, windowTarget(t, deliveryLiveTimeline, sent.Body, "")))
			return sent
		default:
			raw, _ := json.Marshal(frame)
			t.Fatalf("frame = %.400s, want the snapshot of %s, or the refusal of the emptied settings before it", raw, sub)
		}
	}
}

// A delivery hub's expiry recompute held across a reset, holding the population read before it,
// sends nothing once let go: ResetForTest ends the generation it belongs to and starts a new one
// holding the same subscription. The hub runs on a clock the test moves (newStillHubRig), since an
// expiry needs one, so the test calls ResetForTest itself, once a hook-enabled handler on the same
// database has emptied it, as the reset hook's Phase 3 does; the mounted server's own hub is the
// readers test's delivery_hub_recompute row. After it: no frame names the pull requests the reset
// emptied, the subscription's next body frame is the snapshot of the emptied database once
// delivery is configured again, and the next pull request reaches it as a delta. The negative
// control is a ResetForTest that keeps the old generation and only re-arms the snapshot: the held
// expiry then sends its pre-reset body as the snapshot, naming the old pull requests.
func TestDeliveryHubResetDropsAnOldGenerationsExpiry(t *testing.T) {
	// Not parallel: it resets the database through the hook (the reset closes the process's one test
	// gate, testgate.Close, which waits for every gated pass inside it), so it may not run beside a
	// parallel test that holds one open.
	var holdExpiry atomic.Bool
	held, letGo := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	rig := newStillHubRig(t, func(hub *deliveryHub) {
		observe := hub.observe
		hub.observe = func(note deliveryHubNote) {
			observe(note)
			if note.what == "recompute begin" && note.cause == deliveryCauseExpiry && holdExpiry.CompareAndSwap(true, false) {
				close(held)
				<-letGo
			}
		}
	})
	// Registered after the rig's, so it runs first: a failed test never leaves the hub held.
	t.Cleanup(release)
	seedHubSettings(t, rig.database)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("p", presetView(deliveryLiveTimeline, 7, "")))
	conn.snapshot(t, "p")
	rig.settlePastQuiet(t)
	for _, number := range []int{1, 3} {
		upsertPR(t, rig.database, hubPR(number, rig.clock.Now().Add(-time.Hour)))
		rig.passQuiet(t)
		nextDeltaNaming(t, conn, "p", deliveryLiveTimeline, nil, number)
	}
	rig.settlePastQuiet(t)
	var expiry time.Time
	rig.hub.mu.Lock()
	for _, view := range rig.hub.generation.views {
		expiry = view.expiry
	}
	rig.hub.mu.Unlock()
	if expiry.IsZero() {
		t.Fatal("the timeline view's answer names no expiry")
	}
	rig.clock.AwaitArmedAt(t, "the hub's timer for the view's expiry at "+expiry.Format(time.RFC3339Nano), expiry)
	holdExpiry.Store(true)
	rig.clock.Set(expiry)
	testwait.Receive(t, "the view's expiry recompute, held at its begin with the pre-reset population", held)

	// The hook runs on a process of its own on the same database, as another process's would: its
	// check of the horizons made on its store reads its own pool's, not the rig's relay's.
	emptier := newResetRig(t, testServerOptions{store: storetest.SecondProcess(t, rig.database)})
	requireResetAnsweredOK(t, postReset(t, emptier.handler, nil))
	rig.hub.ResetForTest()
	release()

	seedHubSettings(t, rig.database)
	rig.passQuiet(t)
	snapshot := awaitSnapshotOnceConfigured(t, conn, "p", rig.handler, 1, 3)
	upsertPR(t, rig.database, hubPR(2, rig.clock.Now().Add(-time.Hour)))
	rig.passQuiet(t)
	applied, delta := nextDeltaNaming(t, conn, "p", deliveryLiveTimeline, snapshot.Body, 2, 1, 3)
	requireLandsOnGET(t, rig.handler, deliveryLiveTimeline, applied, delta, "")
}
